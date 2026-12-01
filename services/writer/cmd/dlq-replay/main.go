// dlq-replay inspects and replays traces.dlq, the topic where writer-svc, the eval workers and the
// alerter put messages they gave up on.
//
//	dlq-replay inspect          list every message in traces.dlq; commits nothing
//	dlq-replay replay           republish each DeadLetter.payload to its source_topic, then commit
//	dlq-replay inject-demo-gap  demo helper: batches 1,2,4,5 to traces.raw, batch 3 to traces.dlq
//
// inspect and replay read up to the end offsets they see at startup and then exit. Reading "until
// the topic goes quiet" could loop forever: whatever a replay sends back that fails again is
// dead-lettered within seconds, and replay would read it again. Replay also skips (and commits past)
// messages writer-svc could never store, such as one that doesn't decode, because every consumer of
// traces.raw would dead-letter it again and each run would multiply it.
//
// Replay commits under consumer group dlq-replayer, and only after the broker has acked the
// republished messages (acks=all). query-svc's /v1/integrity counts unreplayed messages as the
// topic's end offset minus that group's committed offset, so the group name must not change.
// Replaying the same message twice is safe: every ClickHouse table is a ReplacingMergeTree keyed on
// ids from the message itself, so the second copy collapses under FINAL.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	tracewellv1 "github.com/eugenelacatis/tracewell/proto/tracewellv1"
	"github.com/eugenelacatis/tracewell/services/writer/internal/pipeline"
	"github.com/eugenelacatis/tracewell/services/writer/internal/rows"
)

const (
	topicDLQ = "traces.dlq"
	topicRaw = pipeline.TopicTraces
	group    = "dlq-replayer"
)

const usage = `usage: dlq-replay inspect | replay | inject-demo-gap
env: WRITER_KAFKA_BROKERS (default localhost:9092), TRACEWELL_PROJECT_ID (default proj_dev, inject-demo-gap only)`

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "dlq-replay:", err)
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func run(cmd string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	brokers := kgo.SeedBrokers(strings.Split(env("WRITER_KAFKA_BROKERS", "localhost:9092"), ",")...)
	cl, err := kgo.NewClient(brokers,
		kgo.RequiredAcks(kgo.AllISRAcks()),
		// A DeadLetter payload is a whole traces.raw message, up to ~5 MB, above franz-go's 1 MB default.
		kgo.ProducerBatchMaxBytes(6<<20),
	)
	if err != nil {
		return err
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)

	switch cmd {
	case "inspect":
		return inspect(ctx, adm, brokers, out)
	case "replay":
		return replay(ctx, cl, adm, brokers, out)
	case "inject-demo-gap":
		return injectDemoGap(ctx, cl, env("TRACEWELL_PROJECT_ID", "proj_dev"), out)
	default:
		return fmt.Errorf("unknown command %q\n%s", cmd, usage)
	}
}

func inspect(ctx context.Context, adm *kadm.Client, brokers kgo.Opt, out io.Writer) error {
	start, end, err := dlqBounds(ctx, adm)
	if err != nil {
		return err
	}
	n := 0
	err = readRange(ctx, brokers, start, end, func(recs []*kgo.Record) error {
		for _, r := range recs {
			fmt.Fprintln(out, describe(r))
		}
		n += len(recs)
		return nil
	})
	fmt.Fprintf(out, "%d messages in %s\n", n, topicDLQ)
	return err
}

func replay(ctx context.Context, cl *kgo.Client, adm *kadm.Client, brokers kgo.Opt, out io.Writer) error {
	start, end, err := dlqBounds(ctx, adm)
	if err != nil {
		return err
	}
	committed, err := adm.FetchOffsets(ctx, group)
	if err == nil {
		// A partition-level error must stop us: falling back to the log start would replay
		// everything in that partition again.
		err = committed.Error()
	}
	if err != nil {
		return fmt.Errorf("fetch %s offsets: %w", group, err)
	}
	from := start
	var startAt kadm.Offsets
	for p := range from {
		if o, ok := committed.Lookup(topicDLQ, p); ok && o.At > from[p] {
			from[p] = o.At
		}
		startAt.AddOffset(topicDLQ, p, from[p], -1)
	}
	// Commit where each partition starts, including partitions with nothing to replay.
	// kafka-exporter reports -1 for a partition the group has never committed, which would hold
	// /v1/integrity's dlqMessages above 0 after a full replay on a fresh cluster. from is never
	// behind the committed offset nor past a waiting message, so this skips and repeats nothing.
	resp, err := adm.CommitOffsets(ctx, group, startAt)
	if err == nil {
		err = resp.Error()
	}
	if err != nil {
		return fmt.Errorf("commit %s start offsets: %w", group, err)
	}
	var replayed, skipped int
	err = readRange(ctx, brokers, from, end, func(recs []*kgo.Record) error {
		r, s, err := replayBatch(ctx, cl, adm, recs, out)
		replayed, skipped = replayed+r, skipped+s
		return err
	})
	fmt.Fprintf(out, "replayed %d, skipped %d; offsets committed under group %s\n", replayed, skipped, group)
	return err
}

type producer interface {
	ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults
}

type committer interface {
	CommitOffsets(ctx context.Context, group string, os kadm.Offsets) (kadm.OffsetResponses, error)
}

// replayBatch republishes each DeadLetter's payload to its source topic under the dead letter's
// own key, which every producer of traces.dlq sets to the original message's key (project_id).
//
// A record that replayable rejects is skipped, not republished. writer-svc, the alerter and the
// eval workers would each dead-letter it again, so every run would multiply it. It stays in
// traces.dlq, where inspect still shows it, but its offset is committed so it doesn't count as
// waiting and doesn't hold back later runs.
//
// Offsets, skipped ones included, are committed only after every republished record is acked, so a
// crash in between means a rerun replays them again, which dedupes in ClickHouse. A line per
// record is printed once the commit succeeds.
func replayBatch(ctx context.Context, p producer, c committer, recs []*kgo.Record, out io.Writer) (replayed, skipped int, err error) {
	var offsets kadm.Offsets
	var republish []*kgo.Record
	lines := make([]string, 0, len(recs))
	for _, r := range recs {
		offsets.AddOffset(r.Topic, r.Partition, r.Offset+1, -1) // records arrive in order, so the last one wins
		rec, err := replayable(r)
		if err != nil {
			lines = append(lines, fmt.Sprintf("skipped (%v) %s", err, describe(r)))
			continue
		}
		republish = append(republish, rec)
		lines = append(lines, "replayed "+describe(r))
	}
	if len(republish) > 0 {
		if err := p.ProduceSync(ctx, republish...).FirstErr(); err != nil {
			return 0, 0, fmt.Errorf("republish (nothing committed, rerun to retry): %w", err)
		}
	}
	resp, err := c.CommitOffsets(ctx, group, offsets)
	if err == nil {
		err = resp.Error()
	}
	if err != nil {
		return 0, 0, fmt.Errorf("commit %s offsets (messages were republished; a rerun replays them again, which dedupes): %w", group, err)
	}
	for _, l := range lines {
		fmt.Fprintln(out, l)
	}
	return len(republish), len(recs) - len(republish), nil
}

// replayable returns the record to republish for one traces.dlq record, or why there is none:
// it isn't a DeadLetter, or its payload is one writer-svc can never store. That check is the
// writer's own decode and row conversion, so replay skips exactly what the writer would reject.
func replayable(r *kgo.Record) (*kgo.Record, error) {
	var dl tracewellv1.DeadLetter
	if err := proto.Unmarshal(r.Value, &dl); err != nil {
		return nil, fmt.Errorf("not a DeadLetter: %w", err)
	}
	var err error
	switch dl.SourceTopic {
	case pipeline.TopicTraces:
		var b tracewellv1.IngestBatch
		if err = proto.Unmarshal(dl.Payload, &b); err == nil {
			_, err = rows.FromIngestBatch(&b, 0, 0)
		}
	case pipeline.TopicEvals:
		var e tracewellv1.EvalResult
		if err = proto.Unmarshal(dl.Payload, &e); err == nil {
			_, err = rows.FromEvalResult(&e)
		}
	default:
		err = fmt.Errorf("unknown source_topic %q", dl.SourceTopic)
	}
	if err != nil {
		return nil, err
	}
	return &kgo.Record{Topic: dl.SourceTopic, Key: r.Key, Value: dl.Payload}, nil
}

// dlqBounds returns each traces.dlq partition's first retained offset and its end offset now.
func dlqBounds(ctx context.Context, adm *kadm.Client) (start, end map[int32]int64, err error) {
	list := func(f func(context.Context, ...string) (kadm.ListedOffsets, error)) (map[int32]int64, error) {
		listed, err := f(ctx, topicDLQ)
		if err == nil {
			err = listed.Error()
		}
		if err != nil {
			return nil, fmt.Errorf("list %s offsets: %w", topicDLQ, err)
		}
		m := map[int32]int64{}
		listed.Each(func(o kadm.ListedOffset) { m[o.Partition] = o.Offset })
		return m, nil
	}
	if start, err = list(adm.ListStartOffsets); err != nil {
		return nil, nil, err
	}
	end, err = list(adm.ListEndOffsets)
	return start, end, err
}

// readRange reads traces.dlq from from[p] up to, not including, to[p] in each partition, passing
// each fetch's records to fn. It stops at the first error fn returns.
func readRange(ctx context.Context, brokers kgo.Opt, from, to map[int32]int64, fn func([]*kgo.Record) error) error {
	want := map[int32]kgo.Offset{}
	for p, f := range from {
		if f < to[p] {
			want[p] = kgo.NewOffset().At(f)
		}
	}
	if len(want) == 0 {
		return nil
	}
	cl, err := kgo.NewClient(brokers, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topicDLQ: want}))
	if err != nil {
		return err
	}
	defer cl.Close()

	for len(want) > 0 {
		fetches := cl.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fetches.Err(); err != nil {
			return fmt.Errorf("read %s: %w", topicDLQ, err)
		}
		var recs []*kgo.Record
		fetches.EachRecord(func(r *kgo.Record) {
			if _, ok := want[r.Partition]; !ok || r.Offset >= to[r.Partition] {
				return // written after we started; left for the next run
			}
			recs = append(recs, r)
			if r.Offset+1 >= to[r.Partition] {
				delete(want, r.Partition)
			}
		})
		if len(recs) > 0 {
			if err := fn(recs); err != nil {
				return err
			}
		}
	}
	return nil
}

// describe is one inspect line: where the dead letter sits, where it came from, and for a
// traces.raw batch the sdk_instance_id and batch_seq that /v1/integrity reports as missing.
func describe(r *kgo.Record) string {
	head := fmt.Sprintf("dlq=%d@%d key=%s", r.Partition, r.Offset, r.Key)
	var dl tracewellv1.DeadLetter
	if err := proto.Unmarshal(r.Value, &dl); err != nil {
		return fmt.Sprintf("%s not a DeadLetter: %v", head, err)
	}
	s := fmt.Sprintf("%s source_topic=%s partition=%d offset=%d attempts=%d", head, dl.SourceTopic,
		dl.Partition, dl.Offset, dl.Attempts)
	if dl.SourceTopic == topicRaw {
		var b tracewellv1.IngestBatch
		if err := proto.Unmarshal(dl.Payload, &b); err != nil {
			s += " payload=undecodable"
		} else {
			s += fmt.Sprintf(" sdk_instance_id=%s batch_seq=%d", b.SdkInstanceId, b.BatchSeq)
		}
	}
	return fmt.Sprintf("%s error=%q", s, dl.Error)
}

func injectDemoGap(ctx context.Context, p producer, projectID string, out io.Writer) error {
	instance := randomHex(16)
	raw, dead, err := demoGap(projectID, instance, time.Now())
	if err != nil {
		return err
	}
	// Two sends, dead letter first: if it fails, nothing was sent and a rerun starts clean with a
	// new instance. Only a failure of the second send leaves this instance partial (its gap then
	// can't be fully healed), so that error names it.
	if err := p.ProduceSync(ctx, dead).FirstErr(); err != nil {
		return fmt.Errorf("send batch 3 to %s (nothing sent, rerun): %w", topicDLQ, err)
	}
	if err := p.ProduceSync(ctx, raw...).FirstErr(); err != nil {
		return fmt.Errorf("send batches 1,2,4,5 to %s: sdk_instance_id=%s is left partial, ignore it in /integrity and rerun: %w",
			topicRaw, instance, err)
	}
	fmt.Fprintf(out, "project_id=%s sdk_instance_id=%s: batches 1,2,4,5 sent to %s, batch 3 sent to %s\n",
		projectID, instance, topicRaw, topicDLQ)
	return nil
}

// demoGap builds batches 1..5 for one SDK instance, one trace each, the way ingest-svc would
// publish them. Batch 3 is wrapped in a DeadLetter instead, as if the writer had given up on it.
// It never sat in traces.raw, so its partition and offset are -1.
func demoGap(projectID, instance string, now time.Time) (raw []*kgo.Record, dead *kgo.Record, err error) {
	for seq := uint64(1); seq <= 5; seq++ {
		start := now.Add(-time.Second)
		traceID := randomHex(16)
		b := &tracewellv1.IngestBatch{
			IdempotencyKey: fmt.Sprintf("%s:%d", instance, seq),
			ProjectId:      projectID,
			SdkInstanceId:  instance,
			BatchSeq:       seq,
			Traces: []*tracewellv1.Trace{{
				TraceId:   traceID,
				ProjectId: projectID,
				Name:      "dlq-demo",
				Tags:      []string{"dlq-demo"},
				StartTime: timestamppb.New(start),
				EndTime:   timestamppb.New(now),
				Spans: []*tracewellv1.Span{{
					SpanId:    randomHex(8),
					TraceId:   traceID,
					Name:      "dlq-demo",
					Kind:      tracewellv1.SpanKind_SPAN_KIND_CHAIN,
					StartTime: timestamppb.New(start),
					EndTime:   timestamppb.New(now),
					Status:    tracewellv1.Status_STATUS_OK,
				}},
			}},
		}
		payload, err := proto.Marshal(b)
		if err != nil {
			return nil, nil, err
		}
		if seq != 3 {
			raw = append(raw, &kgo.Record{Topic: topicRaw, Key: []byte(projectID), Value: payload})
			continue
		}
		dl, err := proto.Marshal(&tracewellv1.DeadLetter{
			SourceTopic: topicRaw,
			Partition:   -1,
			Offset:      -1,
			Payload:     payload,
			Error:       "injected by dlq-replay inject-demo-gap",
		})
		if err != nil {
			return nil, nil, err
		}
		dead = &kgo.Record{Topic: topicDLQ, Key: []byte(projectID), Value: dl}
	}
	return raw, dead, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never returns an error (crypto/rand docs, Go 1.24+)
	return hex.EncodeToString(b)
}

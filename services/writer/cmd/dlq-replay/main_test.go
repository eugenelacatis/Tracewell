package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	tracewellv1 "github.com/eugenelacatis/tracewell/proto/tracewellv1"
)

// fakeKafka records produce and commit calls in order. produceErr makes every produce fail.
type fakeKafka struct {
	calls      []string
	produced   []*kgo.Record
	committed  kadm.Offsets
	produceErr error
}

func (f *fakeKafka) ProduceSync(_ context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	f.calls = append(f.calls, "produce")
	var res kgo.ProduceResults
	for _, r := range rs {
		if f.produceErr == nil {
			f.produced = append(f.produced, r)
		}
		res = append(res, kgo.ProduceResult{Record: r, Err: f.produceErr})
	}
	return res
}

func (f *fakeKafka) CommitOffsets(_ context.Context, g string, os kadm.Offsets) (kadm.OffsetResponses, error) {
	if g != group {
		return nil, errors.New("wrong group " + g)
	}
	f.calls = append(f.calls, "commit")
	f.committed = os
	return nil, nil
}

func eval() []byte {
	b, _ := proto.Marshal(&tracewellv1.EvalResult{ProjectId: "proj_a", TraceId: "t", SpanId: "s", Evaluator: "pii"})
	return b
}

func batch(seq uint64) []byte {
	b, _ := proto.Marshal(&tracewellv1.IngestBatch{ProjectId: "proj_a", SdkInstanceId: "inst", BatchSeq: seq})
	return b
}

// dlqRecord wraps payload the way writer-svc's pipeline.deadLetter does.
func dlqRecord(t *testing.T, partition int32, offset int64, sourceTopic string, payload []byte) *kgo.Record {
	t.Helper()
	v, err := proto.Marshal(&tracewellv1.DeadLetter{SourceTopic: sourceTopic, Partition: 2, Offset: 40,
		Payload: payload, Error: "insert failed", Attempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: topicDLQ, Partition: partition, Offset: offset, Key: []byte("proj_a"), Value: v}
}

func TestReplayRoundTrip(t *testing.T) {
	recs := []*kgo.Record{
		dlqRecord(t, 1, 7, topicRaw, batch(3)),
		dlqRecord(t, 1, 8, "evals.results", eval()),
		dlqRecord(t, 4, 0, topicRaw, batch(9)),
	}
	f := &fakeKafka{}
	replayed, skipped, err := replayBatch(context.Background(), f, f, recs, io.Discard)
	if err != nil || replayed != 3 || skipped != 0 {
		t.Fatalf("replayed %d skipped %d err %v, want 3 0 nil", replayed, skipped, err)
	}

	wantTopics := []string{topicRaw, "evals.results", topicRaw}
	wantValues := [][]byte{batch(3), eval(), batch(9)}
	if len(f.produced) != 3 {
		t.Fatalf("produced %d records, want 3", len(f.produced))
	}
	for i, r := range f.produced {
		if r.Topic != wantTopics[i] || string(r.Key) != "proj_a" || !bytes.Equal(r.Value, wantValues[i]) {
			t.Errorf("record %d = %s key %s, want %s key proj_a with the original payload", i, r.Topic, r.Key, wantTopics[i])
		}
	}
	// The committed offset is the next one to read: last replayed + 1, per partition.
	for p, want := range map[int32]int64{1: 9, 4: 1} {
		if got := f.committed[topicDLQ][p].At; got != want {
			t.Errorf("partition %d committed at %d, want %d", p, got, want)
		}
	}
	if strings.Join(f.calls, ",") != "produce,commit" {
		t.Errorf("calls = %v, want produce then commit", f.calls)
	}
}

func TestReplayDoesNotCommitWhenProduceFails(t *testing.T) {
	f := &fakeKafka{produceErr: errors.New("NOT_ENOUGH_REPLICAS")}
	var out bytes.Buffer
	_, _, err := replayBatch(context.Background(), f, f, []*kgo.Record{dlqRecord(t, 0, 0, topicRaw, batch(1))}, &out)
	if err == nil {
		t.Fatal("want an error")
	}
	if f.committed != nil || strings.Join(f.calls, ",") != "produce" {
		t.Errorf("calls = %v, committed = %v; want no commit", f.calls, f.committed)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q; nothing should be reported as replayed", out.String())
	}
}

// Records the writer could never store are skipped but committed past, so they neither multiply
// (every traces.raw consumer would dead-letter them again) nor block later runs.
func TestReplaySkipsWhatTheWriterCannotStore(t *testing.T) {
	noProject, _ := proto.Marshal(&tracewellv1.IngestBatch{BatchSeq: 1})
	notADeadLetter := &kgo.Record{Topic: topicDLQ, Partition: 0, Offset: 0, Value: []byte{0xff, 0xff}}
	recs := []*kgo.Record{
		notADeadLetter,
		dlqRecord(t, 0, 1, "", batch(1)), // no source_topic
		dlqRecord(t, 0, 2, topicRaw, []byte("not-a-protobuf-\xff\xff")), // undecodable payload
		dlqRecord(t, 0, 3, topicRaw, noProject),                         // writer: ErrNoProject
		dlqRecord(t, 0, 4, "evals.results", []byte{0xff, 0xff}),         // undecodable eval
		dlqRecord(t, 0, 5, "evals.results", eval()),                     // the only good one
	}
	f := &fakeKafka{}
	var out bytes.Buffer
	replayed, skipped, err := replayBatch(context.Background(), f, f, recs, &out)
	if err != nil || replayed != 1 || skipped != 5 {
		t.Fatalf("replayed %d skipped %d err %v, want 1 5 nil", replayed, skipped, err)
	}
	if len(f.produced) != 1 || !bytes.Equal(f.produced[0].Value, eval()) {
		t.Errorf("produced %d records, want only the good eval", len(f.produced))
	}
	if got := f.committed[topicDLQ][0].At; got != 6 {
		t.Errorf("committed at %d, want 6 (past the skipped records too)", got)
	}
	if n := strings.Count(out.String(), "skipped ("); n != 5 {
		t.Errorf("%d skipped lines, want 5:\n%s", n, out.String())
	}
}

func TestReplayCommitsWhenEverythingIsSkipped(t *testing.T) {
	f := &fakeKafka{}
	if _, _, err := replayBatch(context.Background(), f, f, []*kgo.Record{dlqRecord(t, 3, 9, topicRaw, []byte{0xff})}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, ",") != "commit" || f.committed[topicDLQ][3].At != 10 {
		t.Errorf("calls = %v, committed = %v; want only a commit at 10", f.calls, f.committed)
	}
}

func TestDescribe(t *testing.T) {
	got := describe(dlqRecord(t, 5, 12, topicRaw, batch(3)))
	want := `dlq=5@12 key=proj_a source_topic=traces.raw partition=2 offset=40 attempts=3 sdk_instance_id=inst batch_seq=3 error="insert failed"`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestInjectDemoGap(t *testing.T) {
	f := &fakeKafka{}
	var out bytes.Buffer
	if err := injectDemoGap(context.Background(), f, "proj_dev", &out); err != nil {
		t.Fatal(err)
	}
	if len(f.produced) != 5 {
		t.Fatalf("produced %d records, want 4 raw batches + 1 dead letter", len(f.produced))
	}
	if f.produced[0].Topic != topicDLQ || strings.Join(f.calls, ",") != "produce,produce" {
		t.Errorf("first record went to %s in calls %v; want the dead letter alone first", f.produced[0].Topic, f.calls)
	}

	var instance string
	var rawSeqs []uint64
	for _, r := range f.produced {
		if string(r.Key) != "proj_dev" {
			t.Errorf("key = %s, want proj_dev", r.Key)
		}
		payload := r.Value
		switch r.Topic {
		case topicRaw:
		case topicDLQ:
			var dl tracewellv1.DeadLetter
			if err := proto.Unmarshal(r.Value, &dl); err != nil || dl.SourceTopic != topicRaw {
				t.Fatalf("dead letter = %v (err %v), want source_topic traces.raw", &dl, err)
			}
			payload = dl.Payload
		default:
			t.Fatalf("unexpected topic %s", r.Topic)
		}
		var b tracewellv1.IngestBatch
		if err := proto.Unmarshal(payload, &b); err != nil {
			t.Fatal(err)
		}
		if instance == "" {
			instance = b.SdkInstanceId
		}
		if b.SdkInstanceId != instance || b.ProjectId != "proj_dev" || len(b.Traces) != 1 {
			t.Errorf("batch %d: instance %s project %s traces %d", b.BatchSeq, b.SdkInstanceId, b.ProjectId, len(b.Traces))
		}
		if r.Topic == topicDLQ {
			if b.BatchSeq != 3 {
				t.Errorf("dead letter holds batch %d, want 3", b.BatchSeq)
			}
		} else {
			rawSeqs = append(rawSeqs, b.BatchSeq)
		}
	}
	if len(rawSeqs) != 4 || rawSeqs[0] != 1 || rawSeqs[1] != 2 || rawSeqs[2] != 4 || rawSeqs[3] != 5 {
		t.Errorf("raw batch_seqs = %v, want [1 2 4 5]", rawSeqs)
	}
}

// If the dead letter can't be sent, the raw batches mustn't be either, or batch 3 would be missing
// with nothing in traces.dlq to replay it from.
func TestInjectDemoGapSendsNothingElseWhenDeadLetterFails(t *testing.T) {
	f := &fakeKafka{produceErr: errors.New("NOT_ENOUGH_REPLICAS")}
	if err := injectDemoGap(context.Background(), f, "proj_dev", io.Discard); err == nil {
		t.Fatal("want an error")
	}
	if strings.Join(f.calls, ",") != "produce" {
		t.Errorf("calls = %v, want a single produce (the dead letter)", f.calls)
	}
}

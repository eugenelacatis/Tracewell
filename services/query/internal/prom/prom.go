// Package prom queries Prometheus instant-query API for live Kafka DLQ and consumer-lag counts.
// Every query uses a 2s timeout and fails open to nil so a Prometheus outage never breaks /v1/integrity.
package prom

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eugenelacatis/tracewell/services/query/internal/model"
)

const (
	queryTimeout = 2 * time.Second

	// DLQMessagesQuery returns unreplayed messages in traces.dlq.
	DLQMessagesQuery = `sum(kafka_topic_partition_current_offset{topic="traces.dlq"}) - (sum(kafka_consumergroup_current_offset{consumergroup="dlq-replayer",topic="traces.dlq"}) or vector(0))`

	// ConsumerLagQuery returns Kafka consumer-group lag per group.
	ConsumerLagQuery = `sum by (consumergroup) (kafka_consumergroup_lag)`
)

type Client struct {
	baseURL string
	http    *http.Client
	logger  *slog.Logger
}

func NewClient(baseURL string, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		http:    &http.Client{Timeout: queryTimeout},
		logger:  logger,
	}
}

type queryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string        `json:"resultType"`
		Result     []vectorEntry `json:"result"`
	} `json:"data"`
}

type vectorEntry struct {
	Metric map[string]string `json:"metric"`
	Value  [2]any            `json:"value"`
}

func (c *Client) instantQuery(ctx context.Context, promQL string) ([]vectorEntry, error) {
	u := c.baseURL + "/api/v1/query?query=" + url.QueryEscape(promQL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus returned status %d", resp.StatusCode)
	}
	var qr queryResponse
	if err := json.NewDecoder(resp.Body).Decode(&qr); err != nil {
		return nil, err
	}
	if qr.Status != "success" {
		return nil, fmt.Errorf("prometheus status %q", qr.Status)
	}
	return qr.Data.Result, nil
}

func parseSampleInt64(v [2]any) (int64, bool) {
	raw, ok := v[1].(string)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	n := int64(math.Round(f))
	if n < 0 {
		n = 0
	}
	return n, true
}

// IntegrityMetrics runs both Kafka exporter queries in parallel under a 2s timeout.
// Each field fails open to nil if Prometheus is unreachable or returns an error.
func (c *Client) IntegrityMetrics(ctx context.Context) (*int64, *model.ConsumerLag) {
	if c == nil || c.baseURL == "" {
		return nil, nil
	}
	qctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	var (
		wg  sync.WaitGroup
		dlq *int64
		lag *model.ConsumerLag
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		entries, err := c.instantQuery(qctx, DLQMessagesQuery)
		if err != nil {
			c.logger.Warn("prometheus dlq query failed", "err", err)
			return
		}
		if len(entries) == 0 {
			return
		}
		if n, ok := parseSampleInt64(entries[0].Value); ok {
			dlq = &n
		}
	}()

	go func() {
		defer wg.Done()
		entries, err := c.instantQuery(qctx, ConsumerLagQuery)
		if err != nil {
			c.logger.Warn("prometheus consumer lag query failed", "err", err)
			return
		}
		out := &model.ConsumerLag{}
		for _, e := range entries {
			n, ok := parseSampleInt64(e.Value)
			if !ok {
				continue
			}
			v := n
			switch e.Metric["consumergroup"] {
			case "writer":
				out.Writer = &v
			case "evals":
				out.Evals = &v
			case "alerter":
				out.Alerter = &v
			}
		}
		lag = out
	}()

	wg.Wait()
	return dlq, lag
}

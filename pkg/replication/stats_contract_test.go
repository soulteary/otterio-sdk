package replication

import (
	"reflect"
	"strings"
	"testing"
)

func TestQueueStatisticsAggregateAcrossNodes(t *testing.T) {
	first := ReplQNodeStats{
		Uptime: 200, Workers: WorkerStat{Curr: 6, Avg: 8, Max: 10},
		QStats:          InQueueMetric{Curr: QStat{Count: 3, Bytes: 9}, Avg: QStat{Count: 2, Bytes: 8}, Max: QStat{Count: 8, Bytes: 42}},
		InProgressStats: InProgressMetric{Curr: QStat{Count: 4, Bytes: 20}, Avg: QStat{Count: 1, Bytes: 7}, Max: QStat{Count: 9, Bytes: 50}},
		XferStats:       map[MetricName]XferStats{Total: {AvgRate: 2, CurrRate: 4, PeakRate: 8}},
		TgtXferStats:    map[string]map[MetricName]XferStats{"target": {Small: {AvgRate: 1, CurrRate: 3, PeakRate: 9}}},
		MRFStats:        ReplMRFStats{LastFailedCount: 2, TotalDroppedCount: 4, TotalDroppedBytes: 1024},
		Retries:         CounterSummary{Last1hr: 2, Last1m: 1, Total: 4},
		Errors:          CounterSummary{Last1hr: 9, Last1m: 2, Total: 16},
	}
	second := ReplQNodeStats{
		Uptime: 100, Workers: WorkerStat{Curr: 8, Avg: 4, Max: 11},
		QStats:          InQueueMetric{Curr: QStat{Count: 1, Bytes: 5}, Avg: QStat{Count: 2, Bytes: 11}, Max: QStat{Count: 3, Bytes: 20}},
		InProgressStats: InProgressMetric{Curr: QStat{Count: 2, Bytes: 10}, Avg: QStat{Count: 3, Bytes: 9}, Max: QStat{Count: 4, Bytes: 17}},
		XferStats:       map[MetricName]XferStats{Total: {AvgRate: 3, CurrRate: 2, PeakRate: 5}},
		MRFStats:        ReplMRFStats{LastFailedCount: 1, TotalDroppedCount: 1, TotalDroppedBytes: 256},
		Retries:         CounterSummary{Last1hr: 4, Last1m: 3, Total: 10},
		Errors:          CounterSummary{Last1hr: 1, Last1m: 1, Total: 5},
	}
	got := (ReplQueueStats{Nodes: []ReplQNodeStats{first, second}}).QStats()
	want := ReplQStats{
		Uptime: 150, Workers: WorkerStat{Curr: 7, Avg: 6, Max: 11},
		QStats:          InQueueMetric{Curr: QStat{Count: 4, Bytes: 14}, Avg: QStat{Count: 4, Bytes: 19}, Max: QStat{Count: 8, Bytes: 42}},
		InProgressStats: InProgressMetric{Curr: QStat{Count: 6, Bytes: 30}, Avg: QStat{Count: 4, Bytes: 16}, Max: QStat{Count: 9, Bytes: 50}},
		XferStats:       map[MetricName]XferStats{Total: {AvgRate: 5, CurrRate: 6, PeakRate: 8}},
		TgtXferStats:    first.TgtXferStats,
		MRFStats:        ReplMRFStats{LastFailedCount: 3, TotalDroppedCount: 5, TotalDroppedBytes: 1280},
		Retries:         CounterSummary{Last1hr: 6, Last1m: 4, Total: 14},
		Errors:          CounterSummary{Last1hr: 10, Last1m: 3, Total: 21},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue statistics = %+v, want %+v", got, want)
	}
}

func TestQueueStatisticsForEmptyCluster(t *testing.T) {
	got := (ReplQueueStats{}).QStats()
	if got.Workers != (WorkerStat{}) || got.Uptime != 0 || len(got.XferStats) != 0 || len(got.TgtXferStats) != 0 {
		t.Fatalf("empty cluster = %+v", got)
	}
}

func TestRemoveRulePreservesLastRuleAndRejectsUnknownID(t *testing.T) {
	c := &Config{Rules: []Rule{{ID: "one"}, {ID: "two"}}}
	if err := c.RemoveRule(Options{ID: "missing"}); err == nil || len(c.Rules) != 2 {
		t.Fatalf("unknown rule removal = %v, remaining = %v", err, c.Rules)
	}
	if err := c.RemoveRule(Options{ID: "two"}); err != nil || len(c.Rules) != 1 || c.Rules[0].ID != "one" {
		t.Fatalf("remove rule = %v, remaining = %v", err, c.Rules)
	}
	if err := c.RemoveRule(Options{ID: "one"}); err == nil || !strings.Contains(err.Error(), "at least one rule") || len(c.Rules) != 1 {
		t.Fatalf("remove final rule = %v, remaining = %v", err, c.Rules)
	}
}

func TestRuleOptionsKeepTagOrder(t *testing.T) {
	single := Rule{Filter: Filter{Tag: Tag{Key: "team", Value: "archive"}}}
	if tags := single.Tags(); tags != "team=archive" {
		t.Fatalf("single tag = %q", tags)
	}
	multiple := Rule{Filter: Filter{And: And{Tags: []Tag{{Key: "state", Value: "ready"}, {Key: "owner", Value: "media"}}}}}
	if tags := multiple.Tags(); tags != "state=ready&owner=media" {
		t.Fatalf("multiple tags = %q", tags)
	}
}

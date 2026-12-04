package replication

import "testing"

func TestReplicationEditTurnsOffDeletionAndExistingObjectProcessing(t *testing.T) {
	var config Config
	if err := config.AddRule(Options{
		Priority: "1", DestBucket: "arn:aws:s3:::replica", RuleStatus: "enable", ReplicateDeleteMarkers: "enable",
		ReplicateDeletes: "enable", ExistingObjectReplicate: "enable", ReplicaSync: "disable",
	}); err != nil {
		t.Fatal(err)
	}
	id := config.Rules[0].ID
	if id == "" {
		t.Fatal("adding a rule without an ID did not generate one")
	}
	if err := config.EditRule(Options{
		ID: id, ReplicateDeleteMarkers: "disable", ReplicateDeletes: "disable",
		ExistingObjectReplicate: "disable", ReplicaSync: "enable",
	}); err != nil {
		t.Fatal(err)
	}
	rule := config.Rules[0]
	if rule.DeleteMarkerReplication.Status != Disabled || rule.DeleteReplication.Status != Disabled ||
		rule.ExistingObjectReplication.Status != Disabled || rule.SourceSelectionCriteria.ReplicaModifications.Status != Enabled {
		t.Fatalf("replication feature settings = %+v", rule)
	}
}

func TestReplicationMetricMergesRetainEachTimeWindow(t *testing.T) {
	left := TimedErrStats{
		LastMinute: RStat{Count: 1, Bytes: 10}, LastHour: RStat{Count: 2, Bytes: 30}, Totals: RStat{Count: 4, Bytes: 50},
	}
	right := TimedErrStats{
		LastMinute: RStat{Count: 2, Bytes: 20}, LastHour: RStat{Count: 4, Bytes: 40}, Totals: RStat{Count: 6, Bytes: 60},
	}
	want := TimedErrStats{
		LastMinute: RStat{Count: 3, Bytes: 30}, LastHour: RStat{Count: 6, Bytes: 70}, Totals: RStat{Count: 10, Bytes: 110},
	}
	if got := left.Add(right); got != want {
		t.Errorf("error stats = %+v, want %+v", got, want)
	}
	rate := XferStats{AvgRate: 3, PeakRate: 4, CurrRate: 2}
	rate.Merge(XferStats{AvgRate: 1, PeakRate: 4, CurrRate: 3})
	if want := (XferStats{AvgRate: 4, PeakRate: 8, CurrRate: 5}); rate != want {
		t.Errorf("transfer rates = %+v, want %+v", rate, want)
	}
}

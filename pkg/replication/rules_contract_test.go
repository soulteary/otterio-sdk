package replication

import (
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
)

const legacyRoleARN = "arn:minio:replication:legacy:target:bucket"

func TestReplicationRuleMigratesLegacyDestinationAfterAddingSecondRule(t *testing.T) {
	var config Config
	if !config.Empty() {
		t.Fatal("zero-value configuration has rules")
	}
	first := Options{
		ID: "legacy", RoleArn: legacyRoleARN, DestBucket: "legacy-bucket", RuleStatus: "enable", Priority: "1",
		ReplicateDeleteMarkers: "enable", ReplicateDeletes: "enable", ExistingObjectReplicate: "enable",
	}
	if err := config.AddRule(first); err != nil {
		t.Fatal(err)
	}
	if config.Role != legacyRoleARN || config.Rules[0].Destination.Bucket != "arn:aws:s3:::legacy-bucket" {
		t.Errorf("legacy configuration = %+v", config)
	}
	second := Options{
		ID: "current", DestBucket: "arn:aws:s3:::current-bucket", RuleStatus: "disable", Priority: "2",
		TagString: "tenant=west", ReplicaSync: "disable", ExistingObjectReplicate: "disable",
	}
	if err := config.AddRule(second); err != nil {
		t.Fatal(err)
	}
	if config.Role != "" || len(config.Rules) != 2 || config.Rules[0].Destination.Bucket != legacyRoleARN {
		t.Fatalf("migrated configuration = %+v", config)
	}
	if got := config.Rules[1]; got.Tags() != second.TagString || got.Status != Disabled ||
		got.SourceSelectionCriteria.ReplicaModifications.Status != Disabled || got.ExistingObjectReplication.Status != Disabled {
		t.Errorf("current replication rule = %+v", got)
	}
	assertReplicationRuleRemoval(t, &config)
}

func assertReplicationRuleRemoval(t *testing.T, config *Config) {
	t.Helper()
	if err := config.RemoveRule(Options{ID: "legacy"}); err != nil {
		t.Fatal(err)
	}
	if err := config.RemoveRule(Options{ID: "legacy"}); err == nil {
		t.Error("removing a missing rule succeeded")
	}
	if err := config.RemoveRule(Options{ID: "current"}); err == nil {
		t.Error("removing the only rule succeeded")
	}
	if len(config.Rules) != 1 || config.Rules[0].ID != "current" {
		t.Errorf("remaining rules = %+v", config.Rules)
	}
}

func TestReplicationRuleEditsKeepUnchangedFields(t *testing.T) {
	var config Config
	if err := config.AddRule(Options{
		ID: "rule", DestBucket: "arn:aws:s3:::replica", RuleStatus: "enable", Priority: "1",
		Prefix: "archive/", TagString: "team=storage&tenant=west",
	}); err != nil {
		t.Fatal(err)
	}
	edit := Options{
		ID: "rule", Prefix: "", TagString: "team=storage", IsTagSet: true,
		StorageClass: "STANDARD_IA", IsSCSet: true, ReplicateDeleteMarkers: "enable",
		ReplicateDeletes: "enable", ExistingObjectReplicate: "enable", ReplicaSync: "disable",
	}
	if err := config.EditRule(edit); err != nil {
		t.Fatal(err)
	}
	payload, err := xml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	var loaded Config
	if err := xml.Unmarshal(payload, &loaded); err != nil {
		t.Fatal(err)
	}
	rule := loaded.Rules[0]
	if rule.ID != "rule" || rule.Status != Enabled || rule.Destination.Bucket != "arn:aws:s3:::replica" || rule.Priority != 1 {
		t.Errorf("unchanged rule values = %+v", rule)
	}
	if rule.Prefix() != "" || rule.Tags() != "team=storage" || !rule.Filter.And.isEmpty() || rule.Destination.StorageClass != "STANDARD_IA" {
		t.Errorf("edited filter or storage class = %+v", rule)
	}
	assertReplicationStatusEdits(t, rule)
}

func assertReplicationStatusEdits(t *testing.T, rule Rule) {
	t.Helper()
	for name, status := range map[string]Status{
		"delete markers": rule.DeleteMarkerReplication.Status, "version deletes": rule.DeleteReplication.Status,
		"existing objects": rule.ExistingObjectReplication.Status,
	} {
		if status != Enabled {
			t.Errorf("%s status = %s, want %s", name, status, Enabled)
		}
	}
	if rule.SourceSelectionCriteria.ReplicaModifications.Status != Disabled {
		t.Error("replica modifications remained enabled")
	}
}

func TestReplicationRuleRejectsInvalidOptionsWithoutUpdatingRules(t *testing.T) {
	valid := Options{ID: "first", Priority: "1", RuleStatus: "enable", DestBucket: "arn:aws:s3:::replica"}
	for _, tc := range []struct {
		name   string
		edit   bool
		change func(*Options)
	}{
		{"invalid role shape", false, func(o *Options) { o.RoleArn = "invalid" }},
		{"unsupported role", false, func(o *Options) { o.RoleArn = "arn:aws:sns:region:account:topic" }},
		{"invalid destination", false, func(o *Options) { o.DestBucket = "plain-bucket" }},
		{"unsupported status", false, func(o *Options) { o.RuleStatus = "pause" }},
		{"malformed tag", false, func(o *Options) { o.TagString = "broken"; o.IsTagSet = true }},
		{"invalid delete marker setting", false, func(o *Options) { o.ReplicateDeleteMarkers = "maybe" }},
		{"invalid delete setting", false, func(o *Options) { o.ReplicateDeletes = "maybe" }},
		{"invalid replica sync setting", false, func(o *Options) { o.ReplicaSync = "maybe" }},
		{"invalid existing object setting", false, func(o *Options) { o.ExistingObjectReplicate = "maybe" }},
		{"duplicate ID", false, func(o *Options) { o.ID = "first" }},
		{"missing rule ID", true, func(o *Options) { o.ID = "" }},
		{"unknown rule", true, func(o *Options) { o.ID = "missing" }},
		{"new destination", true, func(o *Options) { o.DestBucket = "arn:aws:s3:::other" }},
		{"malformed destination", true, func(o *Options) { o.DestBucket = "plain-bucket" }},
		{"malformed edit tag", true, func(o *Options) { o.TagString = "broken"; o.IsTagSet = true }},
		{"invalid edit priority", true, func(o *Options) { o.Priority = "NaN" }},
		{"invalid edit delete marker setting", true, func(o *Options) { o.ReplicateDeleteMarkers = "maybe" }},
		{"invalid edit delete setting", true, func(o *Options) { o.ReplicateDeletes = "maybe" }},
		{"invalid edit replica sync setting", true, func(o *Options) { o.ReplicaSync = "maybe" }},
		{"invalid edit existing object setting", true, func(o *Options) { o.ExistingObjectReplicate = "maybe" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config Config
			if err := config.AddRule(valid); err != nil {
				t.Fatal(err)
			}
			initial := config.Rules[0]
			input := Options{ID: "second", Priority: "2", RuleStatus: "enable", DestBucket: "arn:aws:s3:::replica"}
			apply := config.AddRule
			if tc.edit {
				input = valid
				apply = config.EditRule
			}
			tc.change(&input)
			if err := apply(input); err == nil {
				t.Fatal("invalid options accepted")
			}
			if len(config.Rules) != 1 || !reflect.DeepEqual(config.Rules[0], initial) {
				t.Errorf("configuration changed after rejected update: %+v", config)
			}
		})
	}
}

func TestReplicationRuleValidationChecksFilterAndStatus(t *testing.T) {
	tag := Tag{Key: "team", Value: "storage"}
	for name, rule := range map[string]Rule{
		"oversized ID":            {ID: strings.Repeat("x", 256), Status: Disabled},
		"missing status":          {},
		"unsupported status":      {Status: "Paused"},
		"missing priority":        {Status: Enabled, Priority: -1},
		"prefix and tag":          {Status: Disabled, Filter: Filter{Prefix: "logs/", Tag: tag}},
		"prefix and group":        {Status: Disabled, Filter: Filter{Prefix: "logs/", And: And{Tags: []Tag{tag}}}},
		"tag and group":           {Status: Disabled, Filter: Filter{Tag: tag, And: And{Tags: []Tag{tag}}}},
		"oversized tag key":       {Status: Disabled, Filter: Filter{Tag: Tag{Key: strings.Repeat("x", 129)}}},
		"oversized tag value":     {Status: Disabled, Filter: Filter{Tag: Tag{Key: "key", Value: strings.Repeat("x", 257)}}},
		"invalid existing status": {Status: Disabled, ExistingObjectReplication: ExistingObjectReplication{Status: "Maybe"}},
	} {
		if err := rule.Validate(); err == nil {
			t.Errorf("%s rule accepted", name)
		}
	}
	if err := (SourceSelectionCriteria{ReplicaModifications: ReplicaModifications{Status: "Maybe"}}).Validate(); err == nil {
		t.Error("invalid source criteria accepted")
	}
	for _, criteria := range []SourceSelectionCriteria{{}, {ReplicaModifications: ReplicaModifications{Status: Enabled}}} {
		if err := criteria.Validate(); err != nil {
			t.Errorf("valid source criteria returned %v", err)
		}
	}
}

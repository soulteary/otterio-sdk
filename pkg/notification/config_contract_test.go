package notification

import (
	"encoding/xml"
	"slices"
	"testing"
)

func TestNotificationDestinationsRejectOverlappingEventsAndRemoveByARN(t *testing.T) {
	for _, tc := range []struct {
		name, service string
		add           func(*Configuration, Config) bool
		remove        func(*Configuration, Arn)
		count         func(*Configuration) int
	}{
		{"topic", "sns", (*Configuration).AddTopic, (*Configuration).RemoveTopicByArn, func(c *Configuration) int { return len(c.TopicConfigs) }},
		{"queue", "sqs", (*Configuration).AddQueue, (*Configuration).RemoveQueueByArn, func(c *Configuration) int { return len(c.QueueConfigs) }},
		{"function", "lambda", (*Configuration).AddLambda, (*Configuration).RemoveLambdaByArn, func(c *Configuration) int { return len(c.LambdaConfigs) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := NewArn("aws", tc.service, "us-west-2", "123456789012", "target")
			other := NewArn("aws", tc.service, "us-west-2", "123456789012", "other")
			config := &Configuration{}
			created := NewConfig(target)
			created.AddEvents(ObjectCreatedPut)
			created.AddFilterPrefix("logs/")
			created.AddFilterSuffix(".txt")
			if !tc.add(config, created) || tc.add(config, created) {
				t.Fatal("first selector should be added once")
			}
			removed := created
			removed.Events = []EventType{ObjectRemovedDelete}
			if !tc.add(config, removed) {
				t.Error("distinct event for the same destination rejected")
			}
			otherTarget := NewConfig(other)
			otherTarget.AddEvents(ObjectCreatedPut)
			if !tc.add(config, otherTarget) {
				t.Error("event for another destination rejected")
			}
			if count := tc.count(config); count != 3 {
				t.Errorf("configuration count = %d, want 3", count)
			}
			tc.remove(config, target)
			if count := tc.count(config); count != 1 {
				t.Errorf("configuration count = %d, want 1", count)
			}
			tc.remove(config, other)
			if count := tc.count(config); count != 0 {
				t.Errorf("configuration count = %d, want 0", count)
			}
		})
	}
}

func TestNotificationFiltersReplaceExistingRulesAndRoundTrip(t *testing.T) {
	var cfg Config
	cfg.Arn = NewArn("aws", "sqs", "us-west-2", "123456789012", "archive")
	cfg.ID = "archive-objects"
	cfg.AddEvents(ObjectCreatedPut, ObjectCreatedCopy)
	cfg.AddFilterPrefix("old/")
	cfg.AddFilterSuffix(".tmp")
	cfg.AddFilterPrefix("archive/")
	cfg.AddFilterSuffix(".json")
	want := []FilterRule{{Name: "prefix", Value: "archive/"}, {Name: "suffix", Value: ".json"}}
	if !slices.Equal(cfg.Filter.S3Key.FilterRules, want) {
		t.Fatalf("filter rules = %+v, want %+v", cfg.Filter.S3Key.FilterRules, want)
	}
	var all Configuration
	all.AddQueue(cfg)
	document, err := xml.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Configuration
	if err := xml.Unmarshal(document, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.QueueConfigs) != 1 {
		t.Fatalf("configuration = %+v", decoded)
	}
	queue := decoded.QueueConfigs[0]
	if queue.Queue != cfg.Arn.String() || queue.ID != cfg.ID ||
		!queue.Equal([]EventType{ObjectCreatedCopy, ObjectCreatedPut}, "archive/", ".json") {
		t.Errorf("queue configuration = %+v", queue)
	}
}

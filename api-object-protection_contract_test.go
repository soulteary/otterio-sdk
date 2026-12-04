package minio

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/tags"
)

const protectedVersion = "version/one+two"

type protectionRequest struct {
	method, query string
	status        int
	body, payload string
	header, value string
}

func objectProtectionClient(t *testing.T, want protectionRequest) *Client {
	t.Helper()
	return newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.Method != want.method || r.URL.Path != "/"+settingsBucket+"/"+annotationObject ||
			!query.Has(want.query) || query.Get("versionId") != protectedVersion {
			t.Errorf("request = %s %s, want %s %s for version %q", r.Method, r.URL, want.method, want.query, protectedVersion)
		}
		if want.header != "" && r.Header.Get(want.header) != want.value {
			t.Errorf("%s = %q, want %q", want.header, r.Header.Get(want.header), want.value)
		}
		if want.payload != "" {
			payload, err := io.ReadAll(r.Body)
			if err != nil || string(payload) != want.payload {
				t.Errorf("request payload = %s, %v; want %s", payload, err, want.payload)
			}
		}
		w.WriteHeader(want.status)
		io.WriteString(w, want.body)
	})
}

func TestBucketObjectLockRoundTripsRetentionRules(t *testing.T) {
	mode, duration := Governance, uint(2)
	for _, tc := range []struct {
		name, rule string
		unit       *ValidityUnit
	}{
		{"no default retention", "", nil},
		{"days", "<Days>2</Days>", new(Days)},
		{"years", "<Years>2</Years>", new(Years)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := "<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled>"
			if tc.unit != nil {
				payload += "<Rule><DefaultRetention><Mode>GOVERNANCE</Mode>" + tc.rule + "</DefaultRetention></Rule>"
			}
			payload += "</ObjectLockConfiguration>"
			writer := bucketSettingsClient(t, settingsRequest{
				method: http.MethodPut, query: "object-lock", status: http.StatusOK, want: payload,
			})
			var ruleMode *RetentionMode
			var validity *uint
			if tc.unit != nil {
				ruleMode = &mode
				validity = &duration
			}
			if err := writer.SetBucketObjectLockConfig(t.Context(), settingsBucket, ruleMode, validity, tc.unit); err != nil {
				t.Fatal(err)
			}
			reader := bucketSettingsClient(t, settingsRequest{
				method: http.MethodGet, query: "object-lock", status: http.StatusOK, body: payload,
			})
			enabled, gotMode, gotDuration, gotUnit, err := reader.GetObjectLockConfig(t.Context(), settingsBucket)
			if err != nil || enabled != "Enabled" {
				t.Fatalf("enabled = %q, error = %v", enabled, err)
			}
			assertDefaultRetention(t, ruleMode, validity, tc.unit, gotMode, gotDuration, gotUnit)
		})
	}
}

func assertDefaultRetention(t *testing.T, mode *RetentionMode, duration *uint, unit *ValidityUnit, gotMode *RetentionMode, gotDuration *uint, gotUnit *ValidityUnit) {
	t.Helper()
	if mode == nil {
		if gotMode != nil || gotDuration != nil || gotUnit != nil {
			t.Fatal("bucket without default retention returned a rule")
		}
		return
	}
	if gotMode == nil || *gotMode != *mode || gotDuration == nil || *gotDuration != *duration ||
		gotUnit == nil || *gotUnit != *unit {
		t.Fatalf("retention rule = (%v, %v, %v)", gotMode, gotDuration, gotUnit)
	}
}

func TestBucketObjectLockRejectsInvalidConfiguration(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid configuration sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	mode, duration, unit := Compliance, uint(5), Days
	for _, tc := range []struct {
		name, bucket string
		mode         *RetentionMode
		duration     *uint
		unit         *ValidityUnit
	}{
		{"missing duration", settingsBucket, &mode, nil, &unit},
		{"unknown mode", settingsBucket, new(RetentionMode("other")), &duration, &unit},
		{"unknown unit", settingsBucket, &mode, &duration, new(ValidityUnit("hours"))},
		{"invalid bucket", "bad bucket", &mode, &duration, &unit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := client.SetBucketObjectLockConfig(t.Context(), tc.bucket, tc.mode, tc.duration, tc.unit); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestObjectLegalHoldUsesVersionAndDecodesStatus(t *testing.T) {
	for _, tc := range []struct {
		status LegalHoldStatus
		reply  int
	}{
		{LegalHoldEnabled, http.StatusOK},
		{LegalHoldDisabled, http.StatusNoContent},
	} {
		t.Run(tc.status.String(), func(t *testing.T) {
			payload := "<LegalHold><Status>" + tc.status.String() + "</Status></LegalHold>"
			writer := objectProtectionClient(t, protectionRequest{
				method: http.MethodPut, query: "legal-hold", status: tc.reply, payload: payload,
			})
			err := writer.PutObjectLegalHold(t.Context(), settingsBucket, annotationObject, PutObjectLegalHoldOptions{
				VersionID: protectedVersion, Status: &tc.status,
			})
			if err != nil {
				t.Fatal(err)
			}
			reader := objectProtectionClient(t, protectionRequest{
				method: http.MethodGet, query: "legal-hold", status: http.StatusOK, body: payload,
			})
			status, err := reader.GetObjectLegalHold(t.Context(), settingsBucket, annotationObject, GetObjectLegalHoldOptions{
				VersionID: protectedVersion,
			})
			if err != nil || status == nil || *status != tc.status {
				t.Fatalf("hold status = %v, error = %v", status, err)
			}
		})
	}
}

func TestObjectRetentionSendsUTCDateAndGovernanceBypass(t *testing.T) {
	const payload = "<Retention><Mode>GOVERNANCE</Mode><RetainUntilDate>2030-06-15T10:34:56Z</RetainUntilDate></Retention>"
	mode := Governance
	date := time.Date(2030, time.June, 15, 12, 34, 56, 0, time.FixedZone("east", 2*60*60))
	writer := objectProtectionClient(t, protectionRequest{
		method: http.MethodPut, query: "retention", status: http.StatusNoContent, payload: payload,
		header: amzBypassGovernance, value: "true",
	})
	err := writer.PutObjectRetention(t.Context(), settingsBucket, annotationObject, PutObjectRetentionOptions{
		Mode: &mode, RetainUntilDate: &date, VersionID: protectedVersion, GovernanceBypass: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := objectProtectionClient(t, protectionRequest{
		method: http.MethodGet, query: "retention", status: http.StatusOK, body: payload,
	})
	gotMode, gotDate, err := reader.GetObjectRetention(t.Context(), settingsBucket, annotationObject, protectedVersion)
	if err != nil || gotMode == nil || *gotMode != mode || gotDate == nil || !gotDate.Equal(date) {
		t.Fatalf("retention = (%v, %v), error = %v", gotMode, gotDate, err)
	}
}

func TestObjectTagsCarryVersionAndProxyOption(t *testing.T) {
	const payload = "<Tagging><TagSet><Tag><Key>team</Key><Value>storage + delivery</Value></Tag></TagSet></Tagging>"
	const proxy = "replication-peer"
	tagSet, err := tags.NewTags(map[string]string{"team": "storage + delivery"}, false)
	if err != nil {
		t.Fatal(err)
	}
	internal := AdvancedObjectTaggingOptions{ReplicationProxyRequest: proxy}
	writer := objectProtectionClient(t, protectionRequest{
		method: http.MethodPut, query: "tagging", status: http.StatusOK, payload: payload,
		header: minIOBucketReplicationProxyRequest, value: proxy,
	})
	if err = writer.PutObjectTagging(t.Context(), settingsBucket, annotationObject, tagSet, PutObjectTaggingOptions{
		VersionID: protectedVersion, Internal: internal,
	}); err != nil {
		t.Fatal(err)
	}
	reader := objectProtectionClient(t, protectionRequest{
		method: http.MethodGet, query: "tagging", status: http.StatusOK, body: payload,
		header: minIOBucketReplicationProxyRequest, value: proxy,
	})
	got, err := reader.GetObjectTagging(t.Context(), settingsBucket, annotationObject, GetObjectTaggingOptions{
		VersionID: protectedVersion, Internal: internal,
	})
	if err != nil || got == nil || got.ToMap()["team"] != "storage + delivery" {
		t.Fatalf("tags = %v, error = %v", got, err)
	}
	deleter := objectProtectionClient(t, protectionRequest{
		method: http.MethodDelete, query: "tagging", status: http.StatusNoContent,
		header: minIOBucketReplicationProxyRequest, value: proxy,
	})
	if err = deleter.RemoveObjectTagging(t.Context(), settingsBucket, annotationObject, RemoveObjectTaggingOptions{
		VersionID: protectedVersion, Internal: internal,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestObjectProtectionRejectsServerErrorsAndBrokenXML(t *testing.T) {
	type readProtection func(context.Context, *Client) error
	for _, tc := range []struct {
		query string
		read  readProtection
	}{
		{"legal-hold", func(ctx context.Context, c *Client) error {
			_, err := c.GetObjectLegalHold(ctx, settingsBucket, annotationObject, GetObjectLegalHoldOptions{VersionID: protectedVersion})
			return err
		}},
		{"retention", func(ctx context.Context, c *Client) error {
			_, _, err := c.GetObjectRetention(ctx, settingsBucket, annotationObject, protectedVersion)
			return err
		}},
		{"tagging", func(ctx context.Context, c *Client) error {
			_, err := c.GetObjectTagging(ctx, settingsBucket, annotationObject, GetObjectTaggingOptions{VersionID: protectedVersion})
			return err
		}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			denied := objectProtectionClient(t, protectionRequest{
				method: http.MethodGet, query: tc.query, status: http.StatusForbidden,
				body: "<Error><Code>AccessDenied</Code><Message>version access denied</Message></Error>",
			})
			if err := tc.read(t.Context(), denied); ToErrorResponse(err).Code != "AccessDenied" {
				t.Errorf("access error = %v", err)
			}
			malformed := objectProtectionClient(t, protectionRequest{
				method: http.MethodGet, query: tc.query, status: http.StatusOK, body: "<broken",
			})
			if err := tc.read(t.Context(), malformed); err == nil {
				t.Error("invalid XML accepted")
			}
		})
	}
}

func TestObjectProtectionRejectsBadInputBeforeSending(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid input sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	if err := client.PutObjectLegalHold(t.Context(), settingsBucket, annotationObject, PutObjectLegalHoldOptions{}); err == nil {
		t.Error("empty hold status accepted")
	}
	if err := client.PutObjectLegalHold(t.Context(), settingsBucket, annotationObject, PutObjectLegalHoldOptions{
		Status: new(LegalHoldStatus("OTHER")),
	}); err == nil {
		t.Error("unknown hold status accepted")
	}
	if err := client.PutObjectRetention(t.Context(), settingsBucket, annotationObject, PutObjectRetentionOptions{
		Mode: new(RetentionMode("OTHER")),
	}); err == nil {
		t.Error("unknown retention mode accepted")
	}
	if _, _, err := client.GetObjectRetention(t.Context(), settingsBucket, "", ""); err == nil {
		t.Error("empty retention object accepted")
	}
	if _, err := client.GetObjectLegalHold(t.Context(), settingsBucket, "", GetObjectLegalHoldOptions{}); err == nil {
		t.Error("empty legal-hold object accepted")
	}
	if _, _, _, _, err := client.GetObjectLockConfig(t.Context(), "bad bucket"); err == nil {
		t.Error("invalid lock bucket accepted")
	}
}

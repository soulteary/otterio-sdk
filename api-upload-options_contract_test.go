package minio

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestPutObjectOptionsKeepObjectAndReplicationHeadersDistinct(t *testing.T) {
	const stamp = "2025-07-18T08:09:10Z"
	date := time.Date(2025, time.July, 18, 9, 9, 10, 0, time.FixedZone("east", 60*60))
	opts := PutObjectOptions{
		ContentType: "text/plain", ContentEncoding: "gzip", ContentDisposition: "attachment", ContentLanguage: "en",
		CacheControl: "max-age=60", Expires: date, Mode: Governance, RetainUntilDate: date, LegalHold: LegalHoldEnabled,
		ServerSideEncryption: encrypt.NewSSE(), StorageClass: "STANDARD_IA", WebsiteRedirectLocation: "/archive",
		UserMetadata: map[string]string{"team": "storage", "x-amz-meta-region": "west"},
		UserTags:     map[string]string{"team": "object storage"},
		Internal: AdvancedPutOptions{
			ReplicationStatus: "REPLICA", SourceMTime: date.UTC(), SourceETag: "original", ReplicationRequest: true,
			ReplicationValidityCheck: true, LegalholdTimestamp: date.UTC(), RetentionTimestamp: date.UTC(), TaggingTimestamp: date.UTC(),
		},
	}
	opts.SetMatchETag("current")
	headers := opts.Header()
	for name, want := range map[string]string{
		"Content-Type": "text/plain", "Content-Encoding": "gzip", "Content-Disposition": "attachment", "Content-Language": "en",
		"Cache-Control": "max-age=60", "Expires": "Fri, 18 Jul 2025 08:09:10 GMT",
		amzLockMode: "GOVERNANCE", amzLockRetainUntil: stamp, amzLegalHoldHeader: "ON",
		encrypt.SseGenericHeader: "AES256", amzStorageClass: "STANDARD_IA", amzWebsiteRedirectLocation: "/archive",
		amzBucketReplicationStatus: "REPLICA", minIOBucketSourceMTime: stamp, minIOBucketSourceETag: "original",
		minIOBucketReplicationRequest: "true", minIOBucketReplicationCheck: "true",
		minIOBucketReplicationObjectLegalHoldTimestamp: stamp, minIOBucketReplicationObjectRetentionTimestamp: stamp,
		minIOBucketReplicationTaggingTimestamp: stamp, amzTaggingHeader: "team=object+storage",
		"X-Amz-Meta-Team": "storage", "X-Amz-Meta-Region": "west", "If-Match": `"current"`,
	} {
		if got := headers.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestPutObjectRejectsInvalidOptionsBeforeReadingBody(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid upload options sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for name, opts := range map[string]PutObjectOptions{
		"invalid metadata name":       {UserMetadata: map[string]string{"invalid name": "value"}},
		"invalid metadata value":      {UserMetadata: map[string]string{"key": "line\nbreak"}},
		"standard header in metadata": {UserMetadata: map[string]string{"Content-Type": "application/json"}},
		"retention":                   {Mode: "UNKNOWN"},
		"legal hold":                  {LegalHold: "UNKNOWN"},
		"checksum disabled":           {Checksum: ChecksumCRC32C},
		"metadata checksum disabled":  {UserMetadata: map[string]string{"x-amz-checksum-sha256": "test"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader("data"), 4, opts); err == nil {
				t.Error("invalid options accepted")
			}
		})
	}
	if _, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader("data"), -1,
		PutObjectOptions{DisableMultipart: true}); err == nil {
		t.Error("single PUT accepted unknown size")
	}
}

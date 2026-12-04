package minio

import (
	"encoding/xml"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestGetOptionsPropagateConditionsEncryptionAndQueryParameters(t *testing.T) {
	date := time.Date(2025, time.July, 18, 8, 9, 10, 0, time.UTC)
	key, err := encrypt.NewSSEC(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	opts := GetObjectOptions{
		VersionID: "version+one", PartNumber: 2, ServerSideEncryption: key, Checksum: true,
		Internal: AdvancedGetOptions{ReplicationProxyRequest: "replica-zone"},
	}
	for _, err := range []error{
		opts.SetMatchETag("matched"), opts.SetMatchETagExcept("excepted"),
		opts.SetModified(date), opts.SetUnmodified(date.Add(time.Hour)), opts.SetRange(0, -2),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	opts.SetReqParam("response-content-type", "text/plain")
	opts.AddReqParam("x-filter", "first")
	opts.AddReqParam("x-filter", "second")
	opts.SetReqParam("ignored", "ignored")
	opts.AddReqParam("another-ignored", "ignored")
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		for name, want := range map[string]string{
			"If-Match": `"matched"`, "If-None-Match": `"excepted"`, "Range": "bytes=-2",
			"If-Modified-Since": date.Format(http.TimeFormat), "If-Unmodified-Since": date.Add(time.Hour).Format(http.TimeFormat),
			encrypt.SseCustomerAlgorithm: "AES256", minIOBucketReplicationProxyRequest: "replica-zone",
			"X-Amz-Checksum-Mode": "ENABLED",
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		query := r.URL.Query()
		if query.Get("versionId") != "version+one" || query.Get("partNumber") != "2" ||
			query.Get("response-content-type") != "text/plain" || !slices.Equal(query["x-filter"], []string{"first", "second"}) ||
			query.Has("ignored") || query.Has("another-ignored") {
			t.Errorf("unexpected GET parameters = %v", query)
		}
		w.Header().Set("Last-Modified", date.Format(http.TimeFormat))
		w.Header().Set("Content-Range", "bytes 4-5/6")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "78")
	})
	object, err := client.GetObject(t.Context(), settingsBucket, annotationObject, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	payload, err := io.ReadAll(object)
	if err != nil || string(payload) != "78" {
		t.Errorf("body = %q, error = %v", payload, err)
	}
}

func TestGetOptionsRejectEmptyConditionsAndInvalidRanges(t *testing.T) {
	var opts GetObjectOptions
	for name, err := range map[string]error{
		"empty match":             opts.SetMatchETag(""),
		"empty exclusion":         opts.SetMatchETagExcept(""),
		"missing modified time":   opts.SetModified(time.Time{}),
		"missing unmodified time": opts.SetUnmodified(time.Time{}),
		"negative start":          opts.SetRange(-5, 1),
		"end before start":        opts.SetRange(5, 1),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if len(opts.Header()) != 0 {
		t.Errorf("invalid options produced headers: %v", opts.Header())
	}
}

func TestRestoreObjectSendsVersionAndSelectOutput(t *testing.T) {
	request := RestoreRequest{}
	request.SetDays(3)
	request.SetGlacierJobParameters(GlacierJobParameters{Tier: TierStandard})
	request.SetType(RestoreSelect)
	request.SetTier(TierBulk)
	request.SetDescription("archive recovery")
	request.SetSelectParameters(SelectParameters{Expression: "SELECT * FROM S3Object", ExpressionType: QueryExpressionTypeSQL})
	request.SetOutputLocation(OutputLocation{S3: S3{BucketName: "restored-data", Prefix: "results/"}})
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPost || !q.Has("restore") || q.Get("versionId") != "archived-version" {
			t.Errorf("restore request = %s %s", r.Method, r.URL)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("Content-MD5") != sumMD5Base64(body) {
			t.Errorf("restore body checksum error = %v", err)
		}
		var decoded RestoreRequest
		if err := xml.Unmarshal(body, &decoded); err != nil {
			t.Errorf("restore XML = %q, error = %v", body, err)
		}
		for _, part := range []string{
			"<Days>3</Days>", "<GlacierJobParameters><Tier>Standard</Tier></GlacierJobParameters>",
			"<Type>SELECT</Type>", "<Tier>Bulk</Tier>", "<Description>archive recovery</Description>",
			"<Expression>SELECT * FROM S3Object</Expression>", "<BucketName>restored-data</BucketName>",
		} {
			if !strings.Contains(string(body), part) {
				t.Errorf("restore request missing %q", part)
			}
		}
		w.WriteHeader(http.StatusAccepted)
	})
	if err := client.RestoreObject(t.Context(), settingsBucket, annotationObject, "archived-version", request); err != nil {
		t.Fatal(err)
	}
}

package minio

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestPromptObjectSendsJSONAndReturnsResponseBody(t *testing.T) {
	const lambda = "arn:minio:lambda:zone:account:archive-reader"
	const prompt = "Describe the archived file"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/"+settingsBucket+"/"+annotationObject ||
			r.URL.Query().Get("lambdaArn") != lambda || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("X-Test-Prompt") != "archived file" {
			t.Errorf("prompt request = %s %s, headers = %v", r.Method, r.URL, r.Header)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["prompt"] != prompt || body["tokens"] != float64(20) {
			t.Errorf("prompt body = %+v, error = %v", body, err)
		}
		io.WriteString(w, `{"answer":"Archival record"}`)
	})
	var opts PromptObjectOptions
	opts.LambdaArn = lambda
	opts.AddPromptArg("tokens", 20)
	opts.SetHeader("x-test-prompt", "archived file")
	response, err := client.PromptObject(t.Context(), settingsBucket, annotationObject, prompt, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Close()
	payload, err := io.ReadAll(response)
	if err != nil || string(payload) != `{"answer":"Archival record"}` {
		t.Errorf("prompt response = %q, error = %v", payload, err)
	}
}

func TestPromptObjectRejectsInvalidInputAndReturnsRemoteError(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
			t.Errorf("invalid object sent %s", r.URL)
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>prompt denied</Message></Error>")
	})
	for _, tc := range []struct {
		bucket, object, code string
		options              PromptObjectOptions
	}{
		{"bad bucket", annotationObject, InvalidBucketName, PromptObjectOptions{}},
		{settingsBucket, "", XMinioInvalidObjectName, PromptObjectOptions{}},
		{settingsBucket, annotationObject, "", PromptObjectOptions{PromptArgs: map[string]any{"bad": make(chan int)}}},
		{settingsBucket, annotationObject, "AccessDenied", PromptObjectOptions{}},
	} {
		_, err := client.PromptObject(t.Context(), tc.bucket, tc.object, "sample", tc.options)
		if err == nil || tc.code != "" && ToErrorResponse(err).Code != tc.code {
			t.Errorf("prompting %s/%s error = %v, want %q", tc.bucket, tc.object, err, tc.code)
		}
	}
}

func TestInventoryJobStatusReadsStateAndProgress(t *testing.T) {
	const job = "archive+daily"
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"complete", `{"bucket":"contract-bucket","id":"archive+daily","state":"complete","recordsWritten":17}`, "", http.StatusOK},
		{"malformed body", `{"state":`, "", http.StatusOK},
		{"missing", "<Error><Code>NoSuchKey</Code></Error>", "NoSuchKey", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != http.MethodGet || !q.Has("minio-inventory") || !q.Has("status") || q.Get("id") != job {
					t.Errorf("status request = %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			got, err := client.GetBucketInventoryJobStatus(t.Context(), settingsBucket, job)
			assertInventoryStatus(t, got, err, tc.name == "complete", tc.code, job)
		})
	}
}

func assertInventoryStatus(t *testing.T, got *InventoryJobStatus, err error, complete bool, code, job string) {
	t.Helper()
	if complete {
		if err != nil || got == nil || got.State != "complete" || got.RecordsWritten != 17 || got.Bucket != settingsBucket || got.ID != job {
			t.Fatalf("job status = %+v, error = %v", got, err)
		}
		return
	}
	if err == nil || got != nil || code != "" && ToErrorResponse(err).Code != code {
		t.Fatalf("job status = %+v, error = %v, want %q", got, err, code)
	}
}

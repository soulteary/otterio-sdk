package minio

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestSelectObjectContentValidatesNamesBeforeRequesting(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid select request reached transport: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, tc := range []struct{ bucket, object string }{{"!", "object"}, {settingsBucket, ""}} {
		if result, err := client.SelectObjectContent(t.Context(), tc.bucket, tc.object, SelectObjectOptions{}); result != nil || err == nil {
			t.Fatalf("invalid select (%q, %q) = %v, %v", tc.bucket, tc.object, result, err)
		}
	}
}

func TestSelectObjectContentRejectsAcceptedResponse(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "<Error><Code>InvalidRequest</Code><Message>selection was not started</Message></Error>")
	})
	result, err := client.SelectObjectContent(t.Context(), settingsBucket, annotationObject, SelectObjectOptions{})
	if e := ToErrorResponse(err); result != nil || e.Code != "InvalidRequest" || e.StatusCode != http.StatusAccepted {
		t.Fatalf("select with accepted status = %v, %+v (%v)", result, e, err)
	}
}

func TestSelectCloseDiscardsUnreadRecordsAndReleasesResponse(t *testing.T) {
	body := &synchronizedSelectBody{
		reader: bytes.NewReader(selectEvent("Records", "application/octet-stream", "unread records")),
		closed: make(chan struct{}),
	}
	result, err := NewSelectResults(&http.Response{StatusCode: http.StatusOK, Body: body}, settingsBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := result.Read(make([]byte, 1)); err != nil {
		t.Fatalf("reading first byte: %v", err)
	}
	if err := result.Close(); err != nil {
		t.Fatalf("closing selection: %v", err)
	}
	select {
	case <-body.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing selection did not close the response body")
	}
}

type synchronizedSelectBody struct {
	mu     sync.Mutex
	reader *bytes.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *synchronizedSelectBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reader.Read(p)
}

func (b *synchronizedSelectBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

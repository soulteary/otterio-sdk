package minio

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const annotationObject = "archive/item.txt"

func requireAnnotationRequest(t *testing.T, r *http.Request, method, name, condition string) {
	t.Helper()
	q := r.URL.Query()
	if r.Method != method || r.URL.Path != "/"+settingsBucket+"/"+annotationObject ||
		!q.Has("annotation") || q.Get("versionId") != "version+one" || q.Get("annotationName") != name || q.Has("annotationName") != (name != "") {
		t.Errorf("annotation request = %s %s; want %s for %q, version+one", r.Method, r.URL, method, name)
	}
	if got := r.Header.Get(amzObjectIfMatchHeader); got != condition {
		t.Errorf("conditional ETag = %q, want %q", got, condition)
	}
}

func TestObjectAnnotationVersionedRequests(t *testing.T) {
	const name = "team&retention"
	const payload = "{\"keep\":true}"
	t.Run("put retains content length and condition", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			requireAnnotationRequest(t, r, "PUT", name, `"parent-etag"`)
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != payload || r.ContentLength != int64(len(payload)) {
				t.Errorf("payload = %q, length %d, error %v", body, r.ContentLength, err)
			}
			w.Header().Set("ETag", `"annotation-tag"`)
			w.WriteHeader(http.StatusOK)
		})
		reader := strings.NewReader(payload)
		if _, err := reader.Seek(3, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		etag, err := client.PutObjectAnnotation(t.Context(), settingsBucket, annotationObject, name, reader,
			PutObjectAnnotationOptions{VersionID: "version+one", IfMatch: `"parent-etag"`})
		if err != nil || etag != "annotation-tag" {
			t.Fatalf("put annotation = %q, %v", etag, err)
		}
	})
	t.Run("get streams the selected annotation", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			requireAnnotationRequest(t, r, "GET", name, "")
			_, _ = io.WriteString(w, payload)
		})
		reader, err := client.GetObjectAnnotation(t.Context(), settingsBucket, annotationObject, name, GetObjectAnnotationOptions{VersionID: "version+one"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()
		if got, err := io.ReadAll(reader); err != nil || string(got) != payload {
			t.Fatalf("streamed payload = %q, %v", got, err)
		}
	})
	t.Run("delete retains condition", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			requireAnnotationRequest(t, r, "DELETE", name, `"parent-etag"`)
			w.WriteHeader(http.StatusNoContent)
		})
		if err := client.RemoveObjectAnnotation(t.Context(), settingsBucket, annotationObject, name,
			RemoveObjectAnnotationOptions{VersionID: "version+one", IfMatch: `"parent-etag"`}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestListObjectAnnotationsRetainsItemsWithInvalidTimestamp(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		requireAnnotationRequest(t, r, "GET", "", "")
		_, _ = io.WriteString(w, `<ListObjectAnnotationsOutput>
		  <Annotation><AnnotationName>retention</AnnotationName><Size>13</Size><ETag>"r1"</ETag><LastModified>2026-08-01T10:00:00Z</LastModified></Annotation>
		  <Annotation><AnnotationName>legacy</AnnotationName><Size>2</Size><ETag>"r2"</ETag><LastModified>legacy-time</LastModified></Annotation>
		  <Annotation><AnnotationName>missing-time</AnnotationName><Size>1</Size></Annotation>
		</ListObjectAnnotationsOutput>`)
	})
	got, err := client.ListObjectAnnotations(t.Context(), settingsBucket, annotationObject, ListObjectAnnotationsOptions{VersionID: "version+one"})
	if err != nil || len(got) != 3 {
		t.Fatalf("list annotations = %+v, %v; want three annotations", got, err)
	}
	verified := ObjectAnnotation{Name: "retention", Size: 13, ETag: "r1", LastModified: time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)}
	if got[0] != verified || got[1].Name != "legacy" || got[1].ETag != "r2" || !got[1].LastModified.IsZero() || !got[2].LastModified.IsZero() {
		t.Fatalf("decoded annotations = %+v", got)
	}
}

func TestPutObjectAnnotationValidatesPayloadBeforeIssuingRequest(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected annotation request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, tc := range []struct {
		name, bucket, object, annotation string
		payload                          io.ReadSeeker
	}{
		{"invalid bucket", "bad bucket", annotationObject, "note", strings.NewReader("a")},
		{"invalid object", settingsBucket, "", "note", strings.NewReader("a")},
		{"empty annotation name", settingsBucket, annotationObject, "", strings.NewReader("a")},
		{"long annotation name", settingsBucket, annotationObject, strings.Repeat("n", 513), strings.NewReader("a")},
		{"nil payload", settingsBucket, annotationObject, "note", nil},
		{"empty payload", settingsBucket, annotationObject, "note", strings.NewReader("")},
		{"long payload", settingsBucket, annotationObject, "note", strings.NewReader(strings.Repeat("x", 1<<20+1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := client.PutObjectAnnotation(t.Context(), tc.bucket, tc.object, tc.annotation, tc.payload, PutObjectAnnotationOptions{}); got != "" || err == nil {
				t.Fatalf("invalid input accepted as %q, %v", got, err)
			}
		})
	}
}

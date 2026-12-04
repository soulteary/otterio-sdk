package minio

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestObjectReadAtPreservesSequentialPositionAndObjectMetadata(t *testing.T) {
	const data = "0123456789"
	const tag = "object-version"
	client := newObjectReadCursorClient(t, data, tag)
	object, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	buf := make([]byte, 2)
	if n, err := object.ReadAt(buf, 5); n != 2 || err != nil || string(buf) != "56" {
		t.Fatalf("initial ReadAt = %d %q, error = %v", n, buf, err)
	}
	info, err := object.Stat()
	if err != nil || info.Size != 10 || info.ETag != tag {
		t.Fatalf("metadata after first ReadAt = %+v, error = %v", info, err)
	}
	assertObjectSequentialRead(t, object, buf, "01")
	if n, err := object.ReadAt(buf, 5); n != 2 || err != nil || string(buf) != "56" {
		t.Fatalf("later ReadAt = %d %q, error = %v", n, buf, err)
	}
	assertObjectSequentialRead(t, object, buf, "23")
}

func newObjectReadCursorClient(t *testing.T, data, tag string) *Client {
	t.Helper()
	return newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"`+tag+`"`)
		w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		requestedRange := r.Header.Get("Range")
		if r.Method == http.MethodHead {
			if requestedRange != "" || r.Header.Get("If-Match") != `"`+tag+`"` {
				t.Errorf("metadata request range = %q, ETag condition = %q", requestedRange, r.Header.Get("If-Match"))
			}
			return
		}
		switch requestedRange {
		case "":
			io.WriteString(w, data)
		case "bytes=5-6":
			writeObjectReadRange(w, data, 5, 6)
		case "bytes=2-":
			writeObjectReadRange(w, data, 2, 9)
		default:
			t.Errorf("unexpected range %q", requestedRange)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func writeObjectReadRange(w http.ResponseWriter, data string, beginning, end int) {
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", beginning, end, len(data)))
	w.Header().Set("Content-Length", strconv.Itoa(end-beginning+1))
	w.WriteHeader(http.StatusPartialContent)
	io.WriteString(w, data[beginning:end+1])
}

func assertObjectSequentialRead(t *testing.T, object *Object, buf []byte, want string) {
	t.Helper()
	if n, err := object.Read(buf); n != len(want) || err != nil || string(buf) != want {
		t.Fatalf("sequential read = %d %q, error = %v, want %q", n, buf, err, want)
	}
}

func TestObjectReadAfterSeekKeepsObservedETag(t *testing.T) {
	var requests atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			w.Header().Set("ETag", `"initial"`)
			io.WriteString(w, "first")
		case 2:
			if r.Header.Get("If-Match") != `"initial"` || r.Header.Get("Range") != "bytes=3-" {
				t.Errorf("restarted request lacks source identity or range: %s", r.URL)
			}
			w.WriteHeader(http.StatusPreconditionFailed)
			io.WriteString(w, "<Error><Code>PreconditionFailed</Code><Message>object changed</Message></Error>")
		default:
			t.Error("object continued issuing requests after remote version changed")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	object, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	buf := make([]byte, 1)
	assertObjectSequentialRead(t, object, buf, "f")
	if _, err := object.Seek(3, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if n, err := object.Read(buf); n != 0 || ToErrorResponse(err).Code != "PreconditionFailed" {
		t.Fatalf("read after object change = %d, error = %v", n, err)
	}
	if n, err := object.ReadAt(buf, 0); n != 0 || ToErrorResponse(err).Code != "PreconditionFailed" {
		t.Errorf("ReadAt after object change = %d, error = %v", n, err)
	}
}

func TestObjectMetadataOperationsPropagateFirstFetchErrors(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("metadata unexpectedly fetched payload: %s", r.Method)
		}
		w.WriteHeader(http.StatusForbidden)
	})
	for _, seekFirst := range []bool{false, true} {
		obj, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if seekFirst {
			_, err = obj.Seek(1, io.SeekStart)
		} else {
			_, err = obj.Stat()
		}
		if ToErrorResponse(err).Code != "AccessDenied" {
			t.Errorf("initial metadata fetch returned %v", err)
		}
		obj.Close()
	}
}

func TestAnnotationPayloadSeekFailureDoesNotSendRequest(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("failed annotation reader sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	sentinel := errors.New("annotation stream position unavailable")
	for _, from := range []int{io.SeekStart, io.SeekEnd} {
		reader := &annotationSeekFixture{Reader: strings.NewReader("payload"), failWhence: from, err: sentinel}
		if _, err := client.PutObjectAnnotation(t.Context(), settingsBucket, annotationObject, "note", reader,
			PutObjectAnnotationOptions{}); !errors.Is(err, sentinel) {
			t.Errorf("annotation seek failure = %v, origin = %d", err, from)
		}
	}
}

type annotationSeekFixture struct {
	*strings.Reader
	failWhence int
	err        error
}

func (r *annotationSeekFixture) Seek(offset int64, whence int) (int64, error) {
	if whence == r.failWhence {
		return 0, r.err
	}
	return r.Reader.Seek(offset, whence)
}

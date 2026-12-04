package minio

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestComposeRejectsInvalidRangesAndLayoutsBeforeUploading(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		sourceSize, minPart, maxPart, maxParts int64
		partSize                               uint64
		sources                                []CopySrcOptions
		want                                   string
	}{
		{
			name: "source range exceeds object", sourceSize: 8, minPart: 1, maxPart: 8, maxParts: 4,
			partSize: 4, sources: []CopySrcOptions{{Bucket: settingsBucket, Object: "source", MatchRange: true, Start: 2, End: 8}},
			want: "invalid segment-to-copy",
		},
		{
			name: "first source smaller than minimum", sourceSize: 3, minPart: 4, maxPart: 8, maxParts: 4,
			partSize: 8, sources: composeFixtureSources(2), want: "it is not the last part",
		},
		{
			name: "part size beyond configured maximum", sourceSize: 8, minPart: 4, maxPart: 8, maxParts: 4,
			partSize: 9, sources: composeFixtureSources(1), want: "larger than the maximum part size",
		},
		{
			name: "too many split parts", sourceSize: 9, minPart: 1, maxPart: 10, maxParts: 2,
			partSize: 5, sources: composeFixtureSources(2), want: "requires more than 2 parts",
		},
		{
			name: "object size beyond configured limits", sourceSize: 9, minPart: 1, maxPart: 8, maxParts: 2,
			partSize: 8, sources: composeFixtureSources(2), want: "Cannot compose an object of size",
		},
		{
			name: "balanced splits would be too small", sourceSize: 9, minPart: 4, maxPart: 10, maxParts: 6,
			partSize: 4, sources: composeFixtureSources(1), want: "ranges below the minimum part size",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead {
					t.Errorf("invalid composition sent %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("ETag", "observed")
				w.Header().Set("Content-Length", fmt.Sprint(tc.sourceSize))
				w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			})
			client.limits = UploadLimits{MinPartSize: tc.minPart, MaxPartSize: tc.maxPart, MaxPartsCount: tc.maxParts}
			_, err := client.ComposeObject(t.Context(),
				CopyDestOptions{Bucket: settingsBucket, Object: annotationObject, PartSize: tc.partSize}, tc.sources...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("composition error = %v, want %q", err, tc.want)
			}
		})
	}
}

func composeFixtureSources(n int) []CopySrcOptions {
	srcs := make([]CopySrcOptions, n)
	for i := range srcs {
		srcs[i] = CopySrcOptions{Bucket: settingsBucket, Object: fmt.Sprintf("source-%d", i)}
	}
	return srcs
}

func TestComposeEmptySourceCopiesWithoutMultipartInitiation(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("Content-Length", "0")
			w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			w.Header().Set("ETag", "empty-source")
		case http.MethodPut:
			if source := r.Header.Get("X-Amz-Copy-Source"); source != settingsBucket+"/empty" || r.URL.RawQuery != "" {
				t.Errorf("empty object copy = %s, source = %s", r.URL, source)
			}
			io.WriteString(w, "<CopyObjectResult><ETag>empty-copy</ETag></CopyObjectResult>")
		default:
			t.Errorf("empty source used unexpected method %s", r.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	got, err := client.ComposeObject(t.Context(), CopyDestOptions{Bucket: settingsBucket, Object: annotationObject},
		CopySrcOptions{Bucket: settingsBucket, Object: "empty"})
	if err != nil || got.ETag != "empty-copy" || got.Size != 0 {
		t.Errorf("empty copy = %+v, error = %v", got, err)
	}
}

//go:build !rdma

package minio

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"unsafe"
)

func TestRDMADispatchReturnsUnsupportedWithoutNetwork(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unavailable RDMA request reached HTTP transport: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	client.rdmaEnabled = true
	buffer := unsafe.Pointer(new(byte))
	options := PutObjectOptions{RDMABuffer: buffer, RDMABufferSize: 1}
	for _, withReader := range []bool{false, true} {
		reader := strings.NewReader("x")
		if withReader {
			if _, err := client.PutObject(t.Context(), settingsBucket, annotationObject, reader, 1, options); !errors.Is(err, ErrRDMANotCompiled) {
				t.Errorf("streaming RDMA upload error = %v", err)
			}
		} else if _, err := client.PutObject(t.Context(), settingsBucket, annotationObject, nil, 0, options); !errors.Is(err, ErrRDMANotCompiled) {
			t.Errorf("buffer RDMA upload error = %v", err)
		}
	}
	if _, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{
		RDMABuffer: buffer, RDMABufferSize: 1,
	}); !errors.Is(err, ErrRDMANotCompiled) {
		t.Errorf("RDMA download error = %v", err)
	}
}

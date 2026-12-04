//go:build !rdma

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRDMASmokeCommandReportsMissingSupport(t *testing.T) {
	for _, tc := range []struct {
		name      string
		head, put int
		want      string
	}{
		{"bucket exists", http.StatusOK, 0, "AlignedBuffer"},
		{"bucket created", http.StatusNotFound, http.StatusOK, "AlignedBuffer"},
		{"bucket denied", http.StatusForbidden, 0, "BucketExists:"},
		{"creation denied", http.StatusNotFound, http.StatusForbidden, "MakeBucket:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("location") {
					w.Write([]byte("<LocationConstraint>us-east-1</LocationConstraint>"))
					return
				}
				if strings.TrimSuffix(r.URL.Path, "/") != "/"+testBucket {
					t.Errorf("smoke command request = %s %s", r.Method, r.URL)
				}
				switch r.Method {
				case http.MethodHead:
					w.WriteHeader(tc.head)
				case http.MethodPut:
					if tc.put == 0 {
						t.Error("unexpected create request")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.WriteHeader(tc.put)
				default:
					t.Errorf("unexpected method %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			t.Setenv("MINIO_ENDPOINT", server.URL)
			t.Setenv("MINIO_ACCESS_KEY", "test-access")
			t.Setenv("MINIO_SECRET_KEY", "test-secret")
			if err := run(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("smoke command error = %v, want %q", err, tc.want)
			}
		})
	}
}

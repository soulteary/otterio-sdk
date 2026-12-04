package minio

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultTransportTrustsConfiguredLocalCA(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "trusted by fixture CA")
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "server.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(path, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", path)
	tr, err := DefaultTransport(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.CloseIdleConnections)
	if tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || !tr.DisableCompression {
		t.Error("TLS minimum or compression policy differs from defaults")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "trusted by fixture CA" {
		t.Errorf("local TLS response = %q, error = %v", body, err)
	}
}

func TestRequestRetryTreatsCertificateAndCanceledOperationsAsTerminal(t *testing.T) {
	done, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"caller canceled", done, context.Canceled, false},
		{"transport timeout", t.Context(), context.DeadlineExceeded, true},
		{"transient error", t.Context(), io.ErrUnexpectedEOF, true},
		{"protocol mismatch", t.Context(), &url.Error{Err: errors.New("http: server gave HTTP response to HTTPS client")}, false},
		{"untrusted certificate", t.Context(), &url.Error{Err: x509.UnknownAuthorityError{}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRequestErrorRetryable(tc.ctx, tc.err); got != tc.want {
				t.Errorf("retry decision = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestHealthCheckRejectsShortIntervalAndSecondStart(t *testing.T) {
	client := newTestStatClient(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("configured region should avoid network health probes: %s", r.URL)
	})
	if cancel, err := client.HealthCheck(time.Millisecond); err == nil {
		cancel()
		t.Fatal("health check accepted a subsecond interval")
	}
	cancel, err := client.HealthCheck(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	if cancelAgain, err := client.HealthCheck(time.Minute); err == nil {
		cancelAgain()
		t.Error("health check started twice")
	}
}

type rejectedTraceWriter struct{ err error }

func (w rejectedTraceWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTraceWriterErrorReachesRequestCaller(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "<ListAllMyBucketsResult><Buckets/></ListAllMyBucketsResult>")
	})
	client.maxRetries = 1
	sentinel := errors.New("trace writer is full")
	client.TraceOn(rejectedTraceWriter{err: sentinel})
	if _, err := client.ListBuckets(t.Context()); !errors.Is(err, sentinel) {
		t.Errorf("trace write error = %v", err)
	}
	client.TraceOff()
	if buckets, err := client.ListBuckets(t.Context()); err != nil || len(buckets) != 0 {
		t.Errorf("request with trace disabled = %+v, error = %v", buckets, err)
	}
}

func TestOfflineClientRejectsRequestWithoutTransport(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("offline client sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	cancel, err := client.HealthCheck(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	client.markOffline()
	if _, err := client.ListBuckets(t.Context()); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("offline request error = %v", err)
	}
}

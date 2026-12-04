package minio

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFGetObjectResumesPartialFileWithoutAdvertisedChecksum(t *testing.T) {
	const data = "partially downloaded fixture"
	const prefix = "partially "
	const tag = "file-version"
	destination := t.TempDir()
	filename := filepath.Join(destination, "object.txt")
	partPath := filepath.Join(destination, sum256Hex([]byte("object.txt"+tag))+".part.minio")
	if err := os.WriteFile(partPath, []byte(prefix), 0o600); err != nil {
		t.Fatal(err)
	}
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", tag)
		w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
		if r.Method == http.MethodHead {
			w.Header().Set(amzChecksumMode, "FULL_OBJECT")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			return
		}
		if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", len(prefix)) {
			t.Errorf("resumed GET range = %q", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-len(prefix)))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", len(prefix), len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, data[len(prefix):])
	})
	if err := client.FGetObject(t.Context(), settingsBucket, annotationObject, filename, GetObjectOptions{Checksum: true}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filename)
	if err != nil || string(got) != data {
		t.Errorf("resumed file = %q, error = %v", got, err)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Errorf("temporary file after completed resume: %v", err)
	}
}

func TestFGetObjectRemovesStagedFileWhenRemoteFetchIsDenied(t *testing.T) {
	destination := t.TempDir()
	filename := filepath.Join(destination, "object.txt")
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("ETag", "file-version")
			w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			w.Header().Set("Content-Length", "6")
			return
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	})
	if err := client.FGetObject(t.Context(), settingsBucket, annotationObject, filename, GetObjectOptions{}); ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("file download expected a refusal, got %v", err)
	}
	files, err := os.ReadDir(destination)
	if err != nil || len(files) != 0 {
		t.Errorf("directory after failed remote GET = %v, error = %v", files, err)
	}
}

func TestFGetObjectRejectsUnavailableDestination(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "parent")
	if err := os.WriteFile(parent, []byte("a file, not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("destination error reached %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	if err := client.FGetObject(t.Context(), settingsBucket, annotationObject, filepath.Join(parent, "object"), GetObjectOptions{}); err == nil {
		t.Error("download unexpectedly proceeded under a regular file")
	}
}

func TestGetObjectResponseVerificationCanPreserveAnExplicitVersion(t *testing.T) {
	const version = "version+1"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("versionId") != version {
			t.Errorf("requested version = %q", r.URL.Query().Get("versionId"))
		}
		w.Header().Set("Content-Length", "5")
		w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
		w.Header().Set("X-Amz-Version-Id", version)
		w.Header().Set("ETag", `"read-version"`)
		if r.Method == http.MethodGet {
			io.WriteString(w, "hello")
		}
	})
	got, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{VersionID: version})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	info, err := got.Stat()
	if err != nil || info.VersionID != version {
		t.Fatalf("object version = %s, error = %v", info.VersionID, err)
	}
	buf, err := io.ReadAll(got)
	if err != nil || strings.TrimSpace(string(buf)) != "hello" {
		t.Errorf("object = %q, error = %v", buf, err)
	}
}

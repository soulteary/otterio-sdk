package minio

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func verifyInventoryRequest(t *testing.T, r *http.Request, method string) {
	t.Helper()
	if r.Method != method || strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket || !r.URL.Query().Has("minio-inventory") {
		t.Errorf("request = %s %s, want %s bucket inventory", r.Method, r.URL, method)
	}
}

const (
	inventoryFixtureYAML = "version: 1\n"
	inventoryFixtureID   = "archive+monthly"
)

func TestInventoryGenerateAndPutConfiguration(t *testing.T) {
	const config, id = inventoryFixtureYAML, inventoryFixtureID

	t.Run("generate", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			verifyInventoryRequest(t, r, "GET")
			if q := r.URL.Query(); q.Get("id") != id || !q.Has("generate") {
				t.Errorf("generate query = %v", q)
			}
			_, _ = io.WriteString(w, config)
		})
		if got, err := client.GenerateInventoryConfigYAML(t.Context(), settingsBucket, id); err != nil || got != config {
			t.Fatalf("yaml = %q, %v", got, err)
		}
	})
	t.Run("put", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			verifyInventoryRequest(t, r, "PUT")
			body, err := io.ReadAll(r.Body)
			if r.URL.Query().Get("id") != id || err != nil || string(body) != config || r.Header.Get("Content-MD5") != sumMD5Base64([]byte(config)) {
				t.Errorf("put query = %s, payload = %q, error = %v, checksum = %q", r.URL.RawQuery, body, err, r.Header.Get("Content-MD5"))
			}
			w.WriteHeader(http.StatusOK)
		})
		if err := client.PutBucketInventoryConfiguration(t.Context(), settingsBucket, id, config); err != nil {
			t.Fatal(err)
		}
	})
}

func TestInventoryGetAndDeleteConfiguration(t *testing.T) {
	const config, id = inventoryFixtureYAML, inventoryFixtureID
	t.Run("get", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			verifyInventoryRequest(t, r, "GET")
			if got := r.URL.Query().Get("id"); got != id {
				t.Errorf("requested id = %q, want %q", got, id)
			}
			_, _ = fmt.Fprintf(w, `{"bucket":%q,"id":%q,"yamlDef":%q}`, settingsBucket, id, config)
		})
		got, err := client.GetBucketInventoryConfiguration(t.Context(), settingsBucket, id)
		if err != nil || got == nil || got.ID != id || got.Bucket != settingsBucket || got.YamlDef != config {
			t.Fatalf("configuration = %+v, %v", got, err)
		}
	})
	t.Run("delete", func(t *testing.T) {
		client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
			verifyInventoryRequest(t, r, "DELETE")
			if got := r.URL.Query().Get("id"); got != id {
				t.Errorf("requested id = %q, want %q", got, id)
			}
			w.WriteHeader(http.StatusOK)
		})
		if err := client.DeleteBucketInventoryConfiguration(t.Context(), settingsBucket, id); err != nil {
			t.Fatal(err)
		}
	})
}

func TestInventoryIteratorFollowsTokensAndHonorsConsumerStop(t *testing.T) {
	for _, stopEarly := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop early %t", stopEarly), func(t *testing.T) {
			var requests atomic.Int32
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				verifyInventoryRequest(t, r, "GET")
				requests.Add(1)
				switch token := r.URL.Query().Get("continuation-token"); token {
				case "":
					_, _ = io.WriteString(w, `{"items":[{"id":"first"}],"nextContinuationToken":"a+b="}`)
				case "a+b=":
					_, _ = io.WriteString(w, `{"items":[{"id":"second"}]}`)
				default:
					t.Errorf("unexpected continuation token %q", token)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			var ids []string
			for x, err := range client.ListBucketInventoryConfigurationsIterator(t.Context(), settingsBucket) {
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, x.ID)
				if stopEarly {
					break
				}
			}
			want := []string{"first", "second"}
			if stopEarly {
				want = want[:1]
			}
			if !slices.Equal(ids, want) || int(requests.Load()) != len(want) {
				t.Fatalf("iterator returned %v after %d requests; want %v", ids, requests.Load(), want)
			}
		})
	}
}

func TestInventoryIteratorPropagatesServerError(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifyInventoryRequest(t, r, "GET")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	})
	n := 0
	for item, err := range client.ListBucketInventoryConfigurationsIterator(t.Context(), settingsBucket) {
		n++
		if item.ID != "" || ToErrorResponse(err).Code != "AccessDenied" {
			t.Fatalf("item = %+v, %v; want AccessDenied", item, err)
		}
	}
	if n != 1 {
		t.Fatalf("error yielded %d times, want one", n)
	}
}

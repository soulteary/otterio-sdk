package minio

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/soulteary/otterio-sdk/v7/pkg/replication"
)

func TestBucketReplicationConfiguration(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/replicate"
	cfg := replication.Config{Role: role, Rules: []replication.Rule{{ID: "new", Priority: 3}}}
	requests := make(chan string, 4)
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifyReplicationConfigurationRequest(t, r)
		requests <- r.Method
		switch r.Method {
		case http.MethodPut:
			verifyReplicationUpload(t, r, role)
		case http.MethodGet:
			_, _ = io.WriteString(w, `<ReplicationConfiguration><Role>`+role+`</Role><Rule><ID>current</ID><Priority>4</Priority></Rule></ReplicationConfiguration>`)
		case http.MethodDelete:
		default:
			t.Errorf("unexpected replication method %s", r.Method)
		}
	})
	ctx := t.Context()
	if err := client.SetBucketReplication(ctx, settingsBucket, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := client.GetBucketReplication(ctx, settingsBucket)
	if err != nil || got.Role != role || len(got.Rules) != 1 || got.Rules[0].Priority != 4 || got.Rules[0].ID != "current" {
		t.Fatalf("get bucket replication = %+v, %v", got, err)
	}
	if err := client.SetBucketReplication(ctx, settingsBucket, replication.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := client.RemoveBucketReplication(ctx, settingsBucket); err != nil {
		t.Fatal(err)
	}
	close(requests)
	var methods []string
	for method := range requests {
		methods = append(methods, method)
	}
	if got := strings.Join(methods, ","); got != "PUT,GET,DELETE,DELETE" {
		t.Fatalf("replication methods = %q", got)
	}
}

func verifyReplicationConfigurationRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket || !r.URL.Query().Has("replication") {
		t.Errorf("replication request = %s", r.URL)
	}
}

func verifyReplicationUpload(t *testing.T, r *http.Request, role string) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return
	}
	if r.Header.Get("Content-MD5") != sumMD5Base64(body) {
		t.Error("replication upload omitted payload checksum")
	}
	var request replication.Config
	if err := xml.Unmarshal(body, &request); err != nil || request.Role != role || len(request.Rules) != 1 || request.Rules[0].ID != "new" {
		t.Errorf("replication XML = %+v, %v", request, err)
	}
}

func TestBucketReplicationMetricsAndResync(t *testing.T) {
	const arn = "arn:otterio:replication::zone/target+1"
	const canceledID = "reset-canceled"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeReplicationOperationResponse(t, w, r, arn, canceledID)
	})
	ctx := t.Context()
	verifyBucketReplicationMetrics(t, client)
	if id, err := client.ResetBucketReplication(ctx, settingsBucket, 0); err != nil || id == "" {
		t.Fatalf("reset bucket ID = %q, %v", id, err)
	}
	target, err := client.ResetBucketReplicationOnTarget(ctx, settingsBucket, 150*time.Minute, arn)
	if err != nil || len(target.Targets) != 1 || target.Targets[0].Arn != arn || target.Targets[0].ResetID == "" {
		t.Fatalf("reset target = %+v, %v", target, err)
	}
	status, err := client.GetBucketReplicationResyncStatus(ctx, settingsBucket, arn)
	if err != nil || len(status.Targets) != 1 || status.Targets[0].ResyncStatus != "running" {
		t.Fatalf("resync status = %+v, %v", status, err)
	}
	if id, err := client.CancelBucketReplicationResync(ctx, settingsBucket, arn); err != nil || id != canceledID {
		t.Fatalf("cancel ID = %q, %v; want %q", id, err, canceledID)
	}
	if err := client.CheckBucketReplication(ctx, settingsBucket); err != nil {
		t.Fatal(err)
	}
}

func verifyBucketReplicationMetrics(t *testing.T, client *Client) {
	t.Helper()
	ctx := t.Context()
	v1, err := client.GetBucketReplicationMetrics(ctx, settingsBucket)
	if err != nil || v1.ReplicatedCount != 8 || v1.ReplicatedSize != 128 {
		t.Fatalf("metrics = %+v, %v", v1, err)
	}
	v2, err := client.GetBucketReplicationMetricsV2(ctx, settingsBucket)
	if err != nil || v2.Uptime != 60 || v2.CurrentStats.ReplicaSize != 512 {
		t.Fatalf("metrics v2 = %+v, %v", v2, err)
	}
}

func writeReplicationOperationResponse(t *testing.T, w http.ResponseWriter, r *http.Request, arn, canceledID string) {
	t.Helper()
	if strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket {
		t.Errorf("replication path = %s", r.URL.Path)
	}
	q := r.URL.Query()
	switch {
	case q.Has("replication-metrics"):
		if r.Method != http.MethodGet {
			t.Errorf("metrics method = %s", r.Method)
		}
		switch q.Get("replication-metrics") {
		case "":
			_, _ = io.WriteString(w, `{"replicationCount":8,"completedReplicationSize":128}`)
		case "2":
			_, _ = io.WriteString(w, `{"uptime":60,"currStats":{"replicaSize":512}}`)
		default:
			t.Errorf("unknown metrics version %s", q.Get("replication-metrics"))
		}
	case q.Has("replication-reset"):
		writeReplicationResetResponse(t, w, r, arn)
	case q.Has("replication-reset-status"):
		if r.Method != http.MethodGet || q.Get("arn") != arn {
			t.Errorf("resync status = %s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, `{"target":[{"arn":"`+arn+`","resyncStatus":"running"}]}`)
	case q.Has("replication-reset-cancel"):
		if r.Method != http.MethodPut || q.Get("arn") != arn {
			t.Errorf("resync cancellation = %s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, canceledID)
	case q.Has("replication-check"):
		if r.Method != http.MethodGet {
			t.Errorf("replication check method = %s", r.Method)
		}
	default:
		t.Errorf("unexpected replication request %s", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func writeReplicationResetResponse(t *testing.T, w http.ResponseWriter, r *http.Request, arn string) {
	t.Helper()
	q := r.URL.Query()
	if r.Method != http.MethodPut {
		t.Errorf("reset method = %s", r.Method)
	}
	id := q.Get("reset-id")
	if _, err := uuid.Parse(id); err != nil {
		t.Errorf("reset ID = %q: %v", id, err)
	}
	switch q.Get("arn") {
	case "":
		if q.Has("older-than") {
			t.Errorf("whole-bucket reset should omit zero older-than: %s", r.URL)
		}
	case arn:
		if q.Get("older-than") != "2h30m0s" {
			t.Errorf("target reset duration = %q", q.Get("older-than"))
		}
	default:
		t.Errorf("target ARN = %q", q.Get("arn"))
	}
	_ = json.NewEncoder(w).Encode(replication.ResyncTargetsInfo{Targets: []replication.ResyncTarget{{Arn: q.Get("arn"), ResetID: id}}})
}

func TestBucketReplicationMissingConfigurationAndServiceErrors(t *testing.T) {
	c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("replication") && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>ReplicationConfigurationNotFoundError</Code></Error>`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
	})
	ctx := t.Context()
	cfg, err := c.GetBucketReplication(ctx, settingsBucket)
	if err != nil || !cfg.Empty() {
		t.Fatalf("missing configuration = %+v, %v", cfg, err)
	}
	if err := c.RemoveBucketReplication(ctx, settingsBucket); ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("delete error = %v", err)
	}
	if err := c.CheckBucketReplication(ctx, settingsBucket); ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("check error = %v", err)
	}
	if _, err := c.GetBucketReplicationMetrics(ctx, settingsBucket); ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("metrics error = %v", err)
	}
	if _, err := c.ResetBucketReplication(ctx, settingsBucket, time.Hour); ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("reset error = %v", err)
	}
}

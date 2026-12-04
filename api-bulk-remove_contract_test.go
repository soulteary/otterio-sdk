package minio

import (
	"encoding/xml"
	"io"
	"net/http"
	"reflect"
	"slices"
	"testing"
)

func TestBulkRemoveReportsVersionedResultsAndPerObjectErrors(t *testing.T) {
	items := []ObjectInfo{{Key: "folder/keep?", VersionID: "v+1"}, {Key: "locked", VersionID: "v2"}, {Key: "missing", VersionID: "v3"}}
	c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifyBulkRemoveRequest(t, r, items)
		_, _ = io.WriteString(w, `<DeleteResult>
			<Deleted><Key>folder/keep?</Key><VersionId>v+1</VersionId><DeleteMarker>true</DeleteMarker><DeleteMarkerVersionId>m1</DeleteMarkerVersionId></Deleted>
			<Error><Key>locked</Key><VersionId>v2</VersionId><Code>AccessDenied</Code><Message>object locked</Message></Error>
			<Error><Key>missing</Key><VersionId>v3</VersionId><Code>NoSuchVersion</Code></Error>
		</DeleteResult>`)
	})
	opts := RemoveObjectsOptions{GovernanceBypass: true}
	t.Run("iterator", func(t *testing.T) {
		result, err := c.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(items), opts)
		if err != nil {
			t.Fatal(err)
		}
		verifyBulkRemoveResult(t, slices.Collect(result))
	})
	t.Run("results channel", func(t *testing.T) {
		var got []RemoveObjectResult
		for result := range c.RemoveObjectsWithResult(t.Context(), settingsBucket, objectRemoveStream(items), opts) {
			got = append(got, result)
		}
		verifyBulkRemoveResult(t, got)
	})
	t.Run("errors channel", func(t *testing.T) {
		var got []RemoveObjectError
		for result := range c.RemoveObjects(t.Context(), settingsBucket, objectRemoveStream(items), opts) {
			got = append(got, result)
		}
		if len(got) != 1 || got[0].ObjectName != "locked" || got[0].VersionID != "v2" || ToErrorResponse(got[0].Err).Code != "AccessDenied" {
			t.Fatalf("bulk removal errors = %+v", got)
		}
	})
}

func verifyBulkRemoveRequest(t *testing.T, r *http.Request, items []ObjectInfo) {
	t.Helper()
	if r.Method != http.MethodPost || !r.URL.Query().Has("delete") || r.Header.Get(amzBypassGovernance) != "true" {
		t.Errorf("bulk request = %s %s, governance bypass %q", r.Method, r.URL, r.Header.Get(amzBypassGovernance))
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return
	}
	if got := r.Header.Get("Content-MD5"); got != sumMD5Base64(raw) {
		t.Error("bulk delete checksum does not match its body")
	}
	var req deleteMultiObjects
	if err := xml.Unmarshal(raw, &req); err != nil {
		t.Error(err)
		return
	}
	want := make([]deleteObject, 0, len(items))
	for _, obj := range items {
		want = append(want, deleteObject{Key: obj.Key, VersionID: obj.VersionID})
	}
	if req.Quiet || !reflect.DeepEqual(req.Objects, want) {
		t.Errorf("bulk delete objects = %+v, want %+v", req, want)
	}
}

func verifyBulkRemoveResult(t *testing.T, outcomes []RemoveObjectResult) {
	t.Helper()
	if len(outcomes) != 2 {
		t.Fatalf("bulk removal results = %+v, want success and access error", outcomes)
	}
	for _, got := range outcomes {
		switch got.ObjectName {
		case "folder/keep?":
			if got.Err != nil || got.ObjectVersionID != "v+1" || !got.DeleteMarker || got.DeleteMarkerVersionID != "m1" {
				t.Errorf("deleted object = %+v", got)
			}
		case "locked":
			if got.ObjectVersionID != "v2" || ToErrorResponse(got.Err).Code != "AccessDenied" {
				t.Errorf("locked object = %+v", got)
			}
		default:
			t.Errorf("unexpected object outcome = %+v", got)
		}
	}
}

func objectRemoveStream(items []ObjectInfo) <-chan ObjectInfo {
	ch := make(chan ObjectInfo, len(items))
	for _, item := range items {
		ch <- item
	}
	close(ch)
	return ch
}

func TestBulkRemoveFallsBackToSingleDeleteForNonXMLKey(t *testing.T) {
	const cannotXML = "report\x01archive"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/"+settingsBucket+"/"+cannotXML || r.URL.Query().Get("versionId") != "v/1" {
			t.Errorf("fallback request = %s %s", r.Method, r.URL)
		}
		if r.Header.Get(amzBypassGovernance) != "true" {
			t.Error("single delete did not retain governance bypass")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	items := []ObjectInfo{{Key: cannotXML, VersionID: "v/1"}}
	opts := RemoveObjectsOptions{GovernanceBypass: true}
	seq, err := client.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(items), opts)
	if err != nil {
		t.Fatal(err)
	}
	checkSingleRemoval(t, slices.Collect(seq), cannotXML)
	var channelResults []RemoveObjectResult
	for got := range client.RemoveObjectsWithResult(t.Context(), settingsBucket, objectRemoveStream(items), opts) {
		channelResults = append(channelResults, got)
	}
	checkSingleRemoval(t, channelResults, cannotXML)
}

func checkSingleRemoval(t *testing.T, got []RemoveObjectResult, key string) {
	t.Helper()
	if len(got) != 1 || got[0].Err != nil || got[0].ObjectName != key {
		t.Fatalf("single delete results = %+v", got)
	}
}

func TestBulkRemovePropagatesWholeRequestRejection(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
	})
	items := []ObjectInfo{{Key: "a", VersionID: "1"}, {Key: "b", VersionID: "2"}}
	seq, err := client.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(items), RemoveObjectsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Collect(seq)
	if len(got) != len(items) {
		t.Fatalf("rejected delete affects the whole batch, got %+v", got)
	}
	for i, want := range items {
		if got[i].ObjectName != want.Key || got[i].ObjectVersionID != want.VersionID || ToErrorResponse(got[i].Err).Code != "AccessDenied" {
			t.Errorf("reported batch result = %+v, want rejected %+v", got[i], want)
		}
	}
}

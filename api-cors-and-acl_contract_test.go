package minio

import (
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/cors"
)

func TestBucketCORSWritesReadsAndRemovesRules(t *testing.T) {
	rules := []cors.Rule{{
		ID: "browser-upload", AllowedOrigin: []string{"https://browser.example.invalid"},
		AllowedMethod: []string{"PUT"}, AllowedHeader: []string{"Authorization"},
		ExposeHeader: []string{"ETag"}, MaxAgeSeconds: 60,
	}}
	writer := bucketSettingsClient(t, settingsRequest{
		method: http.MethodPut, query: "cors", status: http.StatusNoContent,
		want: "<AllowedOrigin>https://browser.example.invalid</AllowedOrigin>",
	})
	if err := writer.SetBucketCors(t.Context(), settingsBucket, cors.NewConfig(rules)); err != nil {
		t.Fatal(err)
	}

	reader := bucketSettingsClient(t, settingsRequest{
		method: http.MethodGet, query: "cors", status: http.StatusOK,
		body: "<CORSConfiguration><CORSRule><ID>browser-upload</ID>" +
			"<AllowedMethod>put</AllowedMethod><AllowedOrigin>https://browser.example.invalid</AllowedOrigin>" +
			"<AllowedHeader>Authorization</AllowedHeader><ExposeHeader>ETag</ExposeHeader>" +
			"<MaxAgeSeconds>60</MaxAgeSeconds></CORSRule></CORSConfiguration>",
	})
	got, err := reader.GetBucketCors(t.Context(), settingsBucket)
	if err != nil || got == nil || !reflect.DeepEqual(got.CORSRules, rules) {
		t.Fatalf("CORS rules = %+v, error = %v", got, err)
	}

	deleter := bucketSettingsClient(t, settingsRequest{
		method: http.MethodDelete, query: "cors", status: http.StatusNoContent,
	})
	if err := deleter.SetBucketCors(t.Context(), settingsBucket, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBucketCORSReadErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"absent configuration", "<Error><Code>NoSuchCORSConfiguration</Code></Error>", "", http.StatusNotFound},
		{"denied", "<Error><Code>AccessDenied</Code></Error>", "AccessDenied", http.StatusForbidden},
		{"malformed configuration", "<CORSConfiguration>", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, settingsRequest{method: http.MethodGet, query: "cors", status: tc.status, body: tc.body})
			config, err := client.GetBucketCors(t.Context(), settingsBucket)
			if config != nil {
				t.Errorf("unexpected configuration = %+v", config)
			}
			switch {
			case tc.code != "":
				if ToErrorResponse(err).Code != tc.code {
					t.Errorf("error = %v, want %s", err, tc.code)
				}
			case tc.status == http.StatusOK:
				if err == nil {
					t.Error("malformed configuration accepted")
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

const testACLOwner = "owner-id"

func aclGrant(permission, kind, principal string) string {
	return fmt.Sprintf("<Grant><Grantee><%s>%s</%s></Grantee><Permission>%s</Permission></Grant>",
		kind, principal, kind, permission)
}

func objectACLTestClient(t *testing.T, grants string, aclStatus, statStatus int) *Client {
	t.Helper()
	return newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
			t.Errorf("object path = %s", r.URL.Path)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Has("acl"):
			w.WriteHeader(aclStatus)
			if aclStatus != http.StatusOK {
				io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
				return
			}
			io.WriteString(w, "<AccessControlPolicy><Owner><ID>"+testACLOwner+"</ID><DisplayName>owner</DisplayName></Owner>"+
				"<AccessControlList>"+grants+"</AccessControlList></AccessControlPolicy>")
		case r.Method == http.MethodHead:
			w.Header().Set("Last-Modified", "Wed, 15 Jul 2026 10:02:03 GMT")
			w.Header().Set("ETag", `"object-etag"`)
			w.Header().Set("Content-Length", "7")
			w.WriteHeader(statStatus)
		default:
			t.Errorf("unexpected request = %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func TestObjectACLRecognizesCannedGrants(t *testing.T) {
	owner := aclGrant("FULL_CONTROL", "ID", testACLOwner)
	readAll := aclGrant("READ", "URI", "http://acs.amazonaws.com/groups/global/AllUsers")
	for _, tc := range []struct {
		name, grants string
		count        int
	}{
		{"private", owner, 1},
		{"public-read", owner + readAll, 2},
		{"authenticated-read", owner + aclGrant("READ", "URI", "http://acs.amazonaws.com/groups/global/AuthenticatedUsers"), 2},
		{"bucket-owner-read", owner + aclGrant("READ", "ID", testACLOwner), 2},
		{"public-read-write", owner + readAll + aclGrant("WRITE", "URI", "http://acs.amazonaws.com/groups/global/AllUsers"), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := objectACLTestClient(t, tc.grants, http.StatusOK, http.StatusOK)
			object, err := client.GetObjectACL(t.Context(), settingsBucket, annotationObject)
			if err != nil {
				t.Fatal(err)
			}
			if got := object.Metadata.Get("X-Amz-Acl"); got != tc.name {
				t.Errorf("canned ACL = %q, want %q", got, tc.name)
			}
			if object.Owner.ID != testACLOwner || object.Owner.DisplayName != "owner" ||
				len(object.Grant) != tc.count || object.ETag != "object-etag" || object.Size != 7 {
				t.Errorf("object ACL result = %+v", object)
			}
		})
	}
}

func TestObjectACLReturnsCustomGrantsAndRequestErrors(t *testing.T) {
	custom := aclGrant("READ", "ID", "reader") + aclGrant("WRITE", "ID", "writer") +
		aclGrant("READ_ACP", "ID", "viewer") + aclGrant("WRITE_ACP", "ID", "editor") +
		aclGrant("FULL_CONTROL", "ID", testACLOwner)
	client := objectACLTestClient(t, custom, http.StatusOK, http.StatusOK)
	object, err := client.GetObjectACL(t.Context(), settingsBucket, annotationObject)
	if err != nil {
		t.Fatal(err)
	}
	for header, principal := range map[string]string{
		"X-Amz-Grant-Read": "reader", "X-Amz-Grant-Write": "writer",
		"X-Amz-Grant-Read-Acp": "viewer", "X-Amz-Grant-Write-Acp": "editor",
		"X-Amz-Grant-Full-Control": testACLOwner,
	} {
		if got := object.Metadata.Get(header); got != "id="+principal {
			t.Errorf("%s = %q, want id=%s", header, got, principal)
		}
	}

	for _, tc := range []struct {
		name, code string
		acl, stat  int
	}{
		{"access denied", "AccessDenied", http.StatusForbidden, http.StatusOK},
		{"object missing", "NoSuchKey", http.StatusOK, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := objectACLTestClient(t, custom, tc.acl, tc.stat)
			object, err := client.GetObjectACL(t.Context(), settingsBucket, annotationObject)
			if object != nil || ToErrorResponse(err).Code != tc.code {
				t.Fatalf("object = %v, error = %v; want %s", object, err, tc.code)
			}
		})
	}
}

package signer

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/http"
	"testing"
)

func TestSignV2CanonicalizesLegacySubresourcesAndAmzHeaders(t *testing.T) {
	const stamp = "Fri, 18 Jul 2025 08:09:10 GMT"
	const signedText = "PUT\nfixture-md5\ntext/plain\n" + stamp +
		"\nx-amz-meta-a:one,two\nx-amz-meta-z:last\n/archive-bucket/folder/object%20name?acl&versionId=v+1"
	req := NewRequest(http.MethodPut,
		"https://archive-bucket.s3.amazonaws.com/folder/object%20name?versionId=v%2B1&ignored=value&acl", nil)
	req.Header.Set("Date", stamp)
	req.Header.Set("Content-MD5", "fixture-md5")
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Add("X-Amz-Meta-Z", "last")
	req.Header.Add("X-Amz-Meta-A", "one")
	req.Header.Add("X-Amz-Meta-A", "two")
	req.Header.Set("X-Unrelated", "not signed")
	mac := hmac.New(sha1.New, []byte("test-secret"))
	mac.Write([]byte(signedText))
	want := "AWS test-id:" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if signed := SignV2(*req, "test-id", "test-secret", true); signed.Header.Get("Authorization") != want {
		t.Error("Signature V2 authorization differed from the canonical request fixture")
	}
}

func TestPreSignV2UsesGoogleAccessIDForVirtualHostedEndpoint(t *testing.T) {
	req := NewRequest(http.MethodGet, "https://archive-bucket.storage.googleapis.com/object?acl", nil)
	signed := PreSignV2(*req, "test-id", "test-secret", 120, true)
	q := signed.URL.Query()
	if q.Get("GoogleAccessId") != "test-id" || q.Has("AWSAccessKeyId") || !q.Has("acl") ||
		q.Get("Expires") == "" || q.Get("Signature") == "" {
		t.Errorf("Google presigned query fields = %v", q)
	}
	unsigned := NewRequest(http.MethodGet, "https://archive-bucket.storage.googleapis.com/object?acl", nil)
	anonymous := PreSignV2(*unsigned, "", "", 120, true)
	if got := anonymous.URL.RawQuery; got != "acl" {
		t.Error("anonymous presigning changed the request")
	}
}

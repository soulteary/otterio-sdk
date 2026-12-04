package credentials

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssumeRoleSendsConditionsAndSessionToken(t *testing.T) {
	expiration := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/" {
			t.Errorf("assume role request = %s %s", r.Method, r.URL)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		for field, value := range map[string]string{
			"Action": "AssumeRole", "RoleArn": stsContractRole, "RoleSessionName": "batch-job",
			"ExternalId": "external+id", "Policy": "fixture policy", "TokenRevokeType": "first", "DurationSeconds": "900",
		} {
			if got := r.PostForm.Get(field); got != value {
				t.Errorf("%s = %q, want %q", field, got, value)
			}
		}
		if r.Header.Get("X-Amz-Security-Token") != "source-session" ||
			!strings.Contains(r.Header.Get("Authorization"), "/us-west-2/sts/aws4_request,") {
			t.Error("assume role omitted the token or STS credential scope")
		}
		stsContractResponse(w, "AssumeRole", expiration)
	}))
	t.Cleanup(server.Close)
	creds, err := NewSTSAssumeRole(server.URL, STSAssumeRoleOptions{
		AccessKey: "test-source-id", SecretKey: "test-source-secret", SessionToken: "source-session",
		Location: "us-west-2", RoleARN: stsContractRole, RoleSessionName: "batch-job", ExternalID: "external+id",
		Policy: "fixture policy", TokenRevokeType: "first", DurationSeconds: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	value, err := creds.GetWithContext(&CredContext{Context: t.Context(), Client: server.Client()})
	if err != nil || value.AccessKeyID != "test-issued-id" || value.SessionToken != "test-issued-token" ||
		!value.Expiration.Equal(expiration) || value.SignerType != SignatureV4 {
		t.Errorf("assume role did not return the expected temporary credentials, error = %v", err)
	}
}

func TestAssumeRoleDecodesBothErrorEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"STS", `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Code>AccessDenied</Code><Message>STS denied</Message></Error><RequestId>request</RequestId></ErrorResponse>`, "STS denied"},
		{"S3", "<Error><Code>AccessDenied</Code><Message>S3 denied</Message><RequestId>request</RequestId></Error>", "S3 denied"},
		{"malformed", "<Error", "XML syntax error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			provider := &STSAssumeRole{STSEndpoint: server.URL, Options: STSAssumeRoleOptions{AccessKey: "test-id", SecretKey: "test-secret"}}
			_, err := provider.RetrieveWithCredContext(&CredContext{Context: t.Context(), Client: server.Client()})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("assume role error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestIAMUsesLocalContainerTokenFile(t *testing.T) {
	for _, key := range []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN"} {
		t.Setenv(key, "")
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	const token = "test-pod-token"
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	expiration := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != token {
			t.Error("pod identity did not send the expected method and fixture token")
		}
		fmt.Fprintf(w, `{"AccessKeyId":"pod-test-id","SecretAccessKey":"pod-test-secret","Token":"issued-token","Expiration":%q}`,
			expiration.Format(time.RFC3339))
	}))
	t.Cleanup(server.Close)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", server.URL)
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", tokenFile)
	provider := &IAM{}
	got, err := provider.RetrieveWithCredContext(&CredContext{Context: t.Context(), Client: server.Client()})
	if err != nil || got.AccessKeyID != "pod-test-id" || got.SessionToken != "issued-token" || !got.Expiration.Equal(expiration) {
		t.Errorf("pod identity did not return expected credentials, error = %v", err)
	}
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, err = provider.RetrieveWithCredContext(&CredContext{Context: t.Context(), Client: server.Client()}); err == nil {
		t.Error("missing pod identity token file accepted")
	}
}

func TestFileCredentialAliasSelectionAndChainFallback(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(filename, []byte(`{"version":"10","aliases":{"archive":{"accessKey":"file-test-id","secretKey":"file-test-secret","api":"S3v2"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MINIO_SHARED_CREDENTIALS_FILE", filename)
	t.Setenv("MINIO_ALIAS", "archive")
	missing := &FileMinioClient{Filename: filepath.Join(t.TempDir(), "missing")}
	file := &FileMinioClient{}
	chain := &Chain{Providers: []Provider{missing, file}}
	got, err := chain.Retrieve()
	if err != nil || got.AccessKeyID != "file-test-id" || got.SignerType != SignatureV2 ||
		chain.IsExpired() || !missing.IsExpired() || file.IsExpired() {
		t.Errorf("file alias or fallback state differed, error = %v", err)
	}
	anonymous, err := (&Chain{Providers: []Provider{missing}}).Retrieve()
	if err != nil || anonymous.SignerType != SignatureAnonymous {
		t.Errorf("missing file fallback signer = %s, error = %v", anonymous.SignerType, err)
	}
}

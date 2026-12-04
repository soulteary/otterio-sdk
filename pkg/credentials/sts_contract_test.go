package credentials

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stsContractProvider interface {
	RetrieveWithCredContext(*CredContext) (Value, error)
	Provider
}

const stsContractRole = "arn:aws:iam::123456789012:role/test-role"

type stsContractCase struct {
	action       string
	provider     stsContractProvider
	fields       map[string]string
	queryRequest bool
}

func stsContractCases() []stsContractCase {
	return []stsContractCase{
		{
			action: "AssumeRoleWithLDAPIdentity",
			provider: &LDAPIdentity{
				LDAPUsername: "user+name", LDAPPassword: "test + password",
				Policy: "test policy", RequestedExpiry: 12 * time.Minute, ConfigName: "directory",
				TokenRevokeType: "first",
			},
			fields: map[string]string{
				"LDAPUsername": "user+name", "LDAPPassword": "test + password",
				"Policy": "test policy", "DurationSeconds": "720", "ConfigName": "directory",
				"TokenRevokeType": "first",
			},
		},
		{
			action: "AssumeRoleWithWebIdentity",
			provider: &STSWebIdentity{
				GetWebIDTokenExpiry: func() (*WebIdentityToken, error) {
					return &WebIdentityToken{Token: "web+identity", AccessToken: "test/access", RefreshToken: "refresh=", Expiry: 600}, nil
				},
				RoleARN: stsContractRole, roleSessionName: "test-session",
				Policy: "test policy", TokenRevokeType: "first",
			},
			fields: map[string]string{
				"WebIdentityToken": "web+identity", "WebIdentityAccessToken": "test/access", "WebIdentityRefreshToken": "refresh=",
				"RoleArn": stsContractRole, "RoleSessionName": "test-session", "DurationSeconds": "600",
				"Policy": "test policy", "TokenRevokeType": "first",
			},
		},
		{
			action: "AssumeRoleWithClientGrants",
			provider: &STSClientGrants{
				GetClientGrantsTokenExpiry: func() (*ClientGrantsToken, error) {
					return &ClientGrantsToken{Token: "client+grant", Expiry: 120}, nil
				},
			},
			fields: map[string]string{"Token": "client+grant", "DurationSeconds": "120"},
		},
		{
			action: "AssumeRoleWithCustomToken",
			provider: &CustomTokenIdentity{
				Token: "test-token+one", RoleArn: stsContractRole,
				RequestedExpiry: 10 * time.Minute, TokenRevokeType: "first",
			},
			fields:       map[string]string{"Token": "test-token+one", "RoleArn": stsContractRole, "DurationSeconds": "600", "TokenRevokeType": "first"},
			queryRequest: true,
		},
		{
			action:       "AssumeRoleWithCertificate",
			provider:     &STSCertificateIdentity{S3CredentialLivetime: 12 * time.Minute, TokenRevokeType: "first"},
			fields:       map[string]string{"DurationSeconds": "720", "TokenRevokeType": "first"},
			queryRequest: true,
		},
	}
}

func stsContractResponse(w io.Writer, action string, expiry time.Time) {
	fmt.Fprintf(w, `<%[1]sResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><%[1]sResult><Credentials>`+
		"<AccessKeyId>test-issued-id</AccessKeyId><SecretAccessKey>test-issued-secret</SecretAccessKey>"+
		"<SessionToken>test-issued-token</SessionToken><Expiration>%[2]s</Expiration>"+
		"</Credentials></%[1]sResult></%[1]sResponse>", action, expiry.Format(time.RFC3339))
}

func (tc stsContractCase) assertRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != "/sts" {
		t.Errorf("STS request = %s %s", r.Method, r.URL.Path)
	}
	var fields url.Values
	if tc.queryRequest {
		fields = r.URL.Query()
	} else {
		if err := r.ParseForm(); err != nil {
			t.Errorf("read STS form: %v", err)
		}
		fields = r.PostForm
	}
	if fields.Get("Action") != tc.action || fields.Get("Version") != STSVersion {
		t.Errorf("STS action = %q, version = %q", fields.Get("Action"), fields.Get("Version"))
	}
	for key, want := range tc.fields {
		if fields.Get(key) != want {
			t.Errorf("STS field %s differs from its fixture value", key)
		}
	}
}

func TestSTSProvidersReadTemporaryCredentials(t *testing.T) {
	for _, tc := range stsContractCases() {
		t.Run(tc.action, func(t *testing.T) {
			var calls atomic.Int32
			expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				tc.assertRequest(t, r)
				stsContractResponse(w, tc.action, expiry)
			}))
			t.Cleanup(server.Close)
			cc := &CredContext{Client: server.Client(), Endpoint: server.URL + "/sts", Context: t.Context()}
			creds := New(tc.provider)
			got, err := creds.GetWithContext(cc)
			if err != nil {
				t.Fatal(err)
			}
			if got.AccessKeyID != "test-issued-id" || got.SecretAccessKey != "test-issued-secret" ||
				got.SessionToken != "test-issued-token" || !got.Expiration.Equal(expiry) {
				t.Error("STS provider did not return the expected temporary credentials")
			}
			cached, err := creds.GetWithContext(cc)
			if err != nil || cached != got || calls.Load() != 1 || tc.provider.IsExpired() {
				t.Errorf("cached credential equality = %t, error = %v, request count = %d", cached == got, err, calls.Load())
			}
		})
	}
}

func TestSTSProvidersDistinguishHTTPAndDecodeErrors(t *testing.T) {
	for _, tc := range stsContractCases() {
		t.Run(tc.action, func(t *testing.T) {
			for _, reply := range []struct {
				name   string
				status int
				body   string
				reason string
			}{
				{"S3 access error", http.StatusForbidden, "<Error><Code>AccessDenied</Code><Message>test denial</Message><RequestId>test-request</RequestId></Error>", "test denial"},
				{"malformed successful response", http.StatusOK, "<broken", "XML syntax error"},
			} {
				t.Run(reply.name, func(t *testing.T) {
					server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(reply.status)
						io.WriteString(w, reply.body)
					}))
					t.Cleanup(server.Close)
					_, err := tc.provider.RetrieveWithCredContext(&CredContext{Client: server.Client(), Endpoint: server.URL, Context: t.Context()})
					want := reply.reason
					if tc.action == "AssumeRoleWithCustomToken" && reply.status == http.StatusForbidden {
						want = "403 Forbidden"
					}
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("STS error = %v, want %q", err, want)
					}
				})
			}
		})
	}
}

func TestSTSTokenProviderPropagatesCredentialSourceErrors(t *testing.T) {
	sentinel := errors.New("token source unavailable")
	for name, provider := range map[string]stsContractProvider{
		"web identity": &STSWebIdentity{
			STSEndpoint:         "https://storage.example.invalid",
			GetWebIDTokenExpiry: func() (*WebIdentityToken, error) { return nil, sentinel },
		},
		"client grants": &STSClientGrants{
			STSEndpoint:                "https://storage.example.invalid",
			GetClientGrantsTokenExpiry: func() (*ClientGrantsToken, error) { return nil, sentinel },
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := provider.RetrieveWithCredContext(&CredContext{Context: t.Context()}); !errors.Is(err, sentinel) {
				t.Errorf("credential source error = %v", err)
			}
		})
	}
}

package credentials

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type stsFixtureConstructor func(string) (*Credentials, error)

func stsFixtureConstructors() map[string]stsFixtureConstructor {
	return map[string]stsFixtureConstructor{
		"AssumeRoleWithLDAPIdentity": func(endpoint string) (*Credentials, error) {
			return NewLDAPIdentity(endpoint, "test-user", "test-password",
				LDAPIdentityPolicyOpt("fixture policy"), LDAPIdentityExpiryOpt(10*time.Minute), LDAPIdentityConfigNameOpt("directory"))
		},
		"AssumeRoleWithWebIdentity": func(endpoint string) (*Credentials, error) {
			return NewSTSWebIdentity(endpoint, func() (*WebIdentityToken, error) {
				return &WebIdentityToken{Token: "test-token", Expiry: 600}, nil
			}, WithPolicy("fixture policy"), func(i *STSWebIdentity) { i.RoleARN = stsContractRole })
		},
		"AssumeRoleWithClientGrants": func(endpoint string) (*Credentials, error) {
			return NewSTSClientGrants(endpoint, func() (*ClientGrantsToken, error) {
				return &ClientGrantsToken{Token: "test-token", Expiry: 600}, nil
			})
		},
		"AssumeRoleWithCustomToken": func(endpoint string) (*Credentials, error) {
			return NewCustomTokenCredentials(endpoint, "test-token", stsContractRole, CustomTokenValidityOpt(10*time.Minute))
		},
	}
}

func TestSTSConstructorsPreserveProviderOptions(t *testing.T) {
	for action, build := range stsFixtureConstructors() {
		t.Run(action, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Form.Get("Action") != action || r.Form.Get("DurationSeconds") != "600" {
					t.Errorf("STS options omitted action or requested duration")
				}
				switch action {
				case "AssumeRoleWithWebIdentity":
					if r.Form.Get("RoleSessionName") == "" || r.Form.Get("Policy") != "fixture policy" {
						t.Error("web identity role session or policy omitted")
					}
				case "AssumeRoleWithLDAPIdentity":
					if r.Form.Get("ConfigName") != "directory" || r.Form.Get("Policy") != "fixture policy" {
						t.Error("LDAP identity configuration or policy omitted")
					}
				}
				stsContractResponse(w, action, time.Now().UTC().Add(time.Hour))
			}))
			t.Cleanup(server.Close)
			creds, err := build(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			value, err := creds.GetWithContext(&CredContext{Context: t.Context(), Client: server.Client()})
			if err != nil || value.AccessKeyID != "test-issued-id" {
				t.Errorf("constructor-backed credential request failed: %v", err)
			}
		})
	}
}

func TestCredentialConstructorsRejectIncompleteInputs(t *testing.T) {
	if creds, err := NewSTSWebIdentity("https://storage.example.invalid", nil); err == nil || creds != nil {
		t.Error("web identity accepted a nil token provider")
	}
	if creds, err := NewSTSClientGrants("https://storage.example.invalid", nil); err == nil || creds != nil {
		t.Error("client grants accepted a nil token provider")
	}
	if creds, err := NewSTSAssumeRole("https://storage.example.invalid",
		STSAssumeRoleOptions{AccessKey: "test-id"}); err == nil || creds != nil {
		t.Error("assume role accepted incomplete credentials")
	}
}

func TestCertificateIdentityOptsApplyToTransportAndRequestedDuration(t *testing.T) {
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Query().Get("DurationSeconds") != "600" {
			t.Errorf("certificate request = %s %s", r.Method, r.URL)
		}
		stsContractResponse(w, "AssumeRoleWithCertificate", expiry)
	}))
	t.Cleanup(server.Close)
	creds, err := NewSTSCertificateIdentity(server.URL, tls.Certificate{},
		CertificateIdentityWithExpiry(10*time.Minute), CertificateIdentityWithTransport(server.Client().Transport))
	if err != nil {
		t.Fatal(err)
	}
	got, err := creds.GetWithContext(&CredContext{Context: t.Context()})
	if err != nil || !got.Expiration.Equal(expiry) || got.AccessKeyID != "test-issued-id" {
		t.Errorf("certificate credentials unavailable or expiry incorrect: %v", err)
	}
}

func TestFileOCUsesDefaultAliasInConfiguredFileAndRecoversAfterReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("OC_SHARED_CREDENTIALS_FILE", path)
	t.Setenv("OC_ALIAS", "")
	provider := &FileOC{}
	if _, err := provider.Retrieve(); err == nil || !provider.IsExpired() {
		t.Error("missing OC file did not leave provider expired")
	}
	const file = `{"version":"10","aliases":{"s3":{"accessKey":"file-test-id","secretKey":"file-test-secret","api":"S3v4"}}}`
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := provider.RetrieveWithCredContext(&CredContext{Context: t.Context()}); err != nil || got.AccessKeyID != "file-test-id" || provider.IsExpired() {
		t.Errorf("previously failing provider did not recover: %v", err)
	}
	creds := NewFileOC("", "")
	got, err := creds.Get()
	if err != nil || got.AccessKeyID != "file-test-id" || got.SignerType != SignatureV4 {
		t.Errorf("implicit OC file alias did not return credentials: %v", err)
	}
}

func TestIAMReportsErrorResponseWithoutCachingCredential(t *testing.T) {
	for _, key := range []string{
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"denied", "", "403 Forbidden", http.StatusForbidden},
		{"invalid JSON", "{", "unexpected EOF", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", server.URL)
			provider := &IAM{}
			_, err := provider.RetrieveWithCredContext(&CredContext{Client: server.Client(), Context: t.Context()})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !provider.IsExpired() {
				t.Errorf("IAM failure = %v, expired = %t", err, provider.IsExpired())
			}
		})
	}
}

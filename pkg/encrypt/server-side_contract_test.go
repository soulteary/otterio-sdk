package encrypt

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
)

func TestCustomerEncryptionHeadersAndCopyConversion(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	customer, err := NewSSEC(key)
	if err != nil {
		t.Fatal(err)
	}
	wantKey := base64.StdEncoding.EncodeToString(key)
	key[0] = 255
	for _, tc := range []struct {
		name                           string
		input                          ServerSide
		algorithm, key, digest, absent string
	}{
		{"direct", customer, SseCustomerAlgorithm, SseCustomerKey, SseCustomerKeyMD5, SseCopyCustomerKey},
		{"copy", SSECopy(customer), SseCopyCustomerAlgorithm, SseCopyCustomerKey, SseCopyCustomerKeyMD5, SseCustomerKey},
		{"converted copy", SSE(SSECopy(SSECopy(customer))), SseCustomerAlgorithm, SseCustomerKey, SseCustomerKeyMD5, SseCopyCustomerKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{}
			tc.input.Marshal(headers)
			if tc.input.Type() != SSEC || headers.Get(tc.algorithm) != "AES256" || headers.Get(tc.key) != wantKey ||
				headers.Get(tc.digest) != "tP/LI3N87DFaSk0aoqYgzg==" || headers.Get(tc.absent) != "" {
				t.Errorf("unexpected customer encryption headers for %s", tc.name)
			}
		})
	}
	for _, size := range []int{0, 31, 33} {
		if sse, err := NewSSEC(make([]byte, size)); sse != nil || err == nil {
			t.Errorf("accepted customer key of length %d", size)
		}
	}
}

func TestManagedEncryptionHeadersAndContext(t *testing.T) {
	sse := NewSSE()
	headers := http.Header{}
	SSE(SSECopy(sse)).Marshal(headers)
	if sse.Type() != S3 || headers.Get(SseGenericHeader) != "AES256" || headers.Get(SseKmsKeyID) != "" {
		t.Errorf("SSE-S3 headers = %+v", headers)
	}
	if SSE(nil) != nil || SSECopy(nil) != nil {
		t.Error("nil encryption unexpectedly wrapped")
	}
	kms, err := NewSSEKMS("key-id", map[string]string{"tenant": "storage"})
	if err != nil {
		t.Fatal(err)
	}
	headers = http.Header{}
	SSECopy(kms).Marshal(headers)
	if kms.Type() != KMS || headers.Get(SseGenericHeader) != "aws:kms" || headers.Get(SseKmsKeyID) != "key-id" {
		t.Errorf("SSE-KMS headers = %+v", headers)
	}
	context, err := base64.StdEncoding.DecodeString(headers.Get(SseEncryptionContext))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(context, &decoded); err != nil || len(decoded) != 1 || decoded["tenant"] != "storage" {
		t.Errorf("KMS context = %s, error = %v", context, err)
	}
}

func TestKMSWithoutOptionsOmitsKeyIDAndContext(t *testing.T) {
	withoutOptions, err := NewSSEKMS("", nil)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{}
	withoutOptions.Marshal(headers)
	if len(headers) != 1 || headers.Get(SseGenericHeader) != "aws:kms" {
		t.Errorf("default SSE-KMS headers = %+v", headers)
	}
	if sse, err := NewSSEKMS("key-id", make(chan string)); err == nil || sse != nil {
		t.Error("non-JSON encryption context accepted")
	}
}

func TestDefaultPBKDFProducesCustomerEncryptionKey(t *testing.T) {
	key := DefaultPBKDF([]byte("test password"), []byte("test salt"))
	headers := http.Header{}
	key.Marshal(headers)
	got, err := base64.StdEncoding.DecodeString(headers.Get(SseCustomerKey))
	if err != nil || len(got) != 32 || bytes.Equal(got, make([]byte, 32)) || key.Type() != SSEC {
		t.Errorf("unexpected derived key length = %d, error = %v", len(got), err)
	}
}

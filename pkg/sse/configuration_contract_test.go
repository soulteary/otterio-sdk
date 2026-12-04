package sse

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestDefaultEncryptionConfigurationDistinguishesS3AndKMS(t *testing.T) {
	for _, tc := range []struct {
		name, algorithm, key string
		config               *Configuration
	}{
		{"S3", "AES256", "", NewConfigurationSSES3()},
		{"KMS", "aws:kms", "key+one", NewConfigurationSSEKMS("key+one")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document, err := xml.Marshal(tc.config)
			if err != nil {
				t.Fatal(err)
			}
			var restored Configuration
			if err := xml.Unmarshal(document, &restored); err != nil {
				t.Fatal(err)
			}
			if len(restored.Rules) != 1 || restored.Rules[0].Apply.SSEAlgorithm != tc.algorithm ||
				restored.Rules[0].Apply.KmsMasterKeyID != tc.key {
				t.Errorf("restored configuration = %+v", restored)
			}
			if strings.Contains(string(document), "KMSMasterKeyID") != (tc.key != "") {
				t.Errorf("unexpected key ID serialization: %s", document)
			}
		})
	}
}

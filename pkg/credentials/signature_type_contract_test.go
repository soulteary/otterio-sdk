package credentials

import "testing"

func TestSignatureTypeRenderingAndParsing(t *testing.T) {
	for _, tc := range []struct {
		kind           SignatureType
		display, input string
		parsed         SignatureType
	}{
		{SignatureDefault, "S3v4", "s3V4", SignatureV4},
		{SignatureV4, "S3v4", "S3V4", SignatureV4},
		{SignatureV2, "S3v2", "s3V2", SignatureV2},
		{SignatureV4Streaming, "S3v4Streaming", "s3v4STREAMING", SignatureV4Streaming},
		{SignatureAnonymous, "Anonymous", "unknown", SignatureAnonymous},
	} {
		t.Run(tc.input, func(t *testing.T) {
			if got := tc.kind.String(); got != tc.display {
				t.Errorf("signature kind = %q, want %q", got, tc.display)
			}
			if got := parseSignatureType(tc.input); got != tc.parsed {
				t.Errorf("parsed signature kind = %d, want %d", got, tc.parsed)
			}
		})
	}
}

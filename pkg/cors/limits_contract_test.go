package cors

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
)

func TestConfigAssignsNamespaceForProgrammaticAndParsedRules(t *testing.T) {
	rule := Rule{AllowedOrigin: []string{"https://example.test"}, AllowedMethod: []string{"GET"}}
	cfg := NewConfig([]Rule{rule})
	if cfg.XMLNS != defaultXMLNS || cfg.XMLName.Space != defaultXMLNS || len(cfg.CORSRules) != 1 {
		t.Fatalf("new config = %+v", cfg)
	}
	encoded, err := (Config{CORSRules: []Rule{rule}}).ToXML()
	if err != nil || !strings.Contains(string(encoded), "xmlns=\""+defaultXMLNS+"\"") {
		t.Fatalf("XML without explicit namespace = %s, %v", encoded, err)
	}
	const input = "<CORSConfiguration><CORSRule><AllowedMethod>get</AllowedMethod></CORSRule></CORSConfiguration>"
	parsed, err := ParseBucketCorsConfig(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.XMLNS != defaultXMLNS || len(parsed.CORSRules) != 1 ||
		len(parsed.CORSRules[0].AllowedMethod) != 1 || parsed.CORSRules[0].AllowedMethod[0] != "GET" {
		t.Fatalf("config parsed without namespace = %+v", parsed)
	}
}

func TestParseBucketCorsConfigRejectsDocumentBeyondReadLimit(t *testing.T) {
	input := "<CORSConfiguration><CORSRule><AllowedOrigin>" + strings.Repeat("a", 128<<10) +
		"</AllowedOrigin></CORSRule></CORSConfiguration>"
	var syntaxErr *xml.SyntaxError
	if _, err := ParseBucketCorsConfig(strings.NewReader(input)); !errors.As(err, &syntaxErr) {
		t.Fatalf("document truncated at the read limit = %v, want XML syntax error", err)
	}
}

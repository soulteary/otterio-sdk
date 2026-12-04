package minio

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestSelectCSVOptionsSerializeOnlyConfiguredFields(t *testing.T) {
	var input CSVInputOptions
	input.SetFileHeaderInfo(CSVFileHeaderInfo("USE"))
	input.SetRecordDelimiter("\n")
	input.SetFieldDelimiter(";")
	input.SetQuoteCharacter("'")
	input.SetQuoteEscapeCharacter("")
	input.SetComments("#")
	var output CSVOutputOptions
	output.SetQuoteFields(CSVQuoteFieldsAlways)
	output.SetRecordDelimiter("|")
	output.SetFieldDelimiter(",")
	output.SetQuoteCharacter("")
	output.SetQuoteEscapeCharacter("\\")
	sse, err := encrypt.NewSSEC(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	config := SelectObjectOptions{
		ServerSideEncryption: sse,
		Expression:           "SELECT * FROM S3Object",
		ExpressionType:       QueryExpressionTypeSQL,
		InputSerialization:   SelectObjectInputSerialization{CSV: &input},
		OutputSerialization:  SelectObjectOutputSerialization{CSV: &output},
	}
	document, err := xml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"<FileHeaderInfo>USE</FileHeaderInfo>", "<FieldDelimiter>;</FieldDelimiter>",
		"<QuoteEscapeCharacter></QuoteEscapeCharacter>", "<Comments>#</Comments>", "<QuoteFields>Always</QuoteFields>",
		"<RecordDelimiter>|</RecordDelimiter>", "<FieldDelimiter>,</FieldDelimiter>",
		"<QuoteCharacter></QuoteCharacter>", "<QuoteEscapeCharacter>\\</QuoteEscapeCharacter>",
	} {
		if !strings.Contains(string(document), field) {
			t.Errorf("missing option %s in %s", field, document)
		}
	}
	if h := config.Header(); h.Get(encrypt.SseCustomerAlgorithm) != "AES256" || h.Get(encrypt.SseCustomerKeyMD5) == "" {
		t.Error("SSE-C selection did not include encryption headers")
	}
}

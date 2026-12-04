package minio

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func selectFrame(headers [][2]string, payload string) []byte {
	var fields []byte
	for _, field := range headers {
		fields = append(fields, byte(len(field[0])))
		fields = append(fields, field[0]...)
		fields = append(fields, 7)
		fields = binary.BigEndian.AppendUint16(fields, uint16(len(field[1])))
		fields = append(fields, field[1]...)
	}
	length := uint32(16 + len(fields) + len(payload))
	frame := binary.BigEndian.AppendUint32(nil, length)
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(fields)))
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
	frame = append(frame, fields...)
	frame = append(frame, payload...)
	return binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
}

func selectEvent(name, format, payload string) []byte {
	return selectFrame([][2]string{{":message-type", "event"}, {":event-type", name}, {":content-type", format}}, payload)
}

func TestSelectObjectContentStreamsRecordsAndMetadata(t *testing.T) {
	const expression = "SELECT * FROM S3Object WHERE score < 5"
	input := &CSVInputOptions{}
	input.SetFileHeaderInfo(CSVFileHeaderInfoUse)
	input.SetFieldDelimiter(";")
	input.SetRecordDelimiter("\n")
	input.SetQuoteCharacter("'")
	input.SetQuoteEscapeCharacter("'")
	input.SetComments("")
	output := &CSVOutputOptions{}
	output.SetQuoteFields(CSVQuoteFieldsAsNeeded)
	output.SetFieldDelimiter(";")
	output.SetRecordDelimiter("\n")
	output.SetQuoteCharacter("'")
	output.SetQuoteEscapeCharacter("'")
	sse, err := encrypt.NewSSEC(bytes.Repeat([]byte{0x41}, 32))
	if err != nil {
		t.Fatal(err)
	}
	c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifySelectObjectRequest(t, r, expression)
		for _, frame := range [][]byte{
			selectEvent("Records", "application/octet-stream", "alice;3\n"),
			selectEvent("Progress", "text/xml", `<Progress><BytesScanned>12</BytesScanned><BytesProcessed>10</BytesProcessed><BytesReturned>8</BytesReturned></Progress>`),
			selectEvent("Records", "application/octet-stream", "bob;2\n"),
			selectEvent("Stats", "text/xml", `<Stats><BytesScanned>30</BytesScanned><BytesProcessed>29</BytesProcessed><BytesReturned>14</BytesReturned></Stats>`),
			selectEvent("End", "", ""),
		} {
			_, _ = w.Write(frame)
		}
	})
	options := SelectObjectOptions{
		ServerSideEncryption: sse, Expression: expression, ExpressionType: QueryExpressionTypeSQL,
		InputSerialization:  SelectObjectInputSerialization{CompressionType: SelectCompressionGZIP, CSV: input},
		OutputSerialization: SelectObjectOutputSerialization{CSV: output},
	}
	options.RequestProgress.Enabled = true
	result, err := c.SelectObjectContent(t.Context(), settingsBucket, "scores.csv", options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = result.Close() }()
	data, err := io.ReadAll(result)
	if err != nil || string(data) != "alice;3\nbob;2\n" {
		t.Fatalf("records = %q, %v", data, err)
	}
	if p := result.Progress(); p.BytesScanned != 12 || p.BytesProcessed != 10 || p.BytesReturned != 8 {
		t.Fatalf("progress = %+v", p)
	}
	if s := result.Stats(); s.BytesScanned != 30 || s.BytesProcessed != 29 || s.BytesReturned != 14 {
		t.Fatalf("stats = %+v", s)
	}
}

func verifySelectObjectRequest(t *testing.T, r *http.Request, expression string) {
	t.Helper()
	if q := r.URL.Query(); r.Method != http.MethodPost || r.URL.Path != "/"+settingsBucket+"/scores.csv" || !q.Has("select") || q.Get("select-type") != "2" {
		t.Errorf("select request = %s %s", r.Method, r.URL)
	}
	var request SelectObjectOptions
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return
	}
	if err := xml.Unmarshal(body, &request); err != nil {
		t.Error(err)
		return
	}
	if r.Header.Get("Content-MD5") != sumMD5Base64(body) || r.Header.Get("X-Amz-Server-Side-Encryption-Customer-Algorithm") != "AES256" {
		t.Error("missing request checksum or customer encryption header")
	}
	if request.Expression != expression || request.ExpressionType != QueryExpressionTypeSQL || !request.RequestProgress.Enabled || request.InputSerialization.CompressionType != SelectCompressionGZIP {
		t.Errorf("select options = %+v", request)
	}
	for _, element := range []string{"<FileHeaderInfo>USE</FileHeaderInfo>", "<FieldDelimiter>;</FieldDelimiter>", "<Comments></Comments>", "<QuoteFields>AsNeeded</QuoteFields>"} {
		if !bytes.Contains(body, []byte(element)) {
			t.Errorf("missing %q in request", element)
		}
	}
}

func TestSelectJSONSerializationIncludesExplicitEmptyValues(t *testing.T) {
	var input JSONInputOptions
	input.SetType(JSONLinesType)
	var output JSONOutputOptions
	output.SetRecordDelimiter("")
	opts := SelectObjectOptions{
		ServerSideEncryption: encrypt.NewSSE(),
		InputSerialization:   SelectObjectInputSerialization{JSON: &input},
		OutputSerialization:  SelectObjectOutputSerialization{JSON: &output},
	}
	data, err := xml.Marshal(opts)
	if err != nil || !bytes.Contains(data, []byte("<JSON><Type>LINES</Type></JSON>")) ||
		!bytes.Contains(data, []byte("<JSON><RecordDelimiter></RecordDelimiter></JSON>")) {
		t.Fatalf("JSON options = %s, %v", data, err)
	}
	if h := opts.Header(); len(h) != 0 {
		t.Fatalf("server-side AES option sent a write-only header: %v", h)
	}
}

type selectTestBody struct {
	*bytes.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *selectTestBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestSelectResultsSurfacesStreamErrors(t *testing.T) {
	badPrelude := selectEvent("Records", "application/octet-stream", "x")
	badPrelude[11] ^= 1
	badMessage := selectEvent("Records", "application/octet-stream", "x")
	badMessage[len(badMessage)-1] ^= 1
	for _, tc := range []struct {
		name, message string
		data          []byte
	}{
		{"truncated prelude", "unexpected EOF", badPrelude[:6]},
		{"incorrect prelude checksum", "Checksum Mismatch", badPrelude},
		{"incorrect message checksum", "Checksum Mismatch", badMessage},
		{"malformed progress", "unexpected EOF", selectEvent("Progress", "text/xml", `<Progress>`)},
		{"malformed stats", "unexpected EOF", selectEvent("Stats", "text/xml", `<Stats>`)},
		{"wrong progress media type", "Unexpected content-type", selectEvent("Progress", "application/octet-stream", "")},
		{"wrong stats media type", "Unexpected content-type", selectEvent("Stats", "application/octet-stream", "")},
		{"selection failed", `InvalidScanRange:"outside object"`, selectFrame([][2]string{{":message-type", "error"}, {":error-code", "InvalidScanRange"}, {":error-message", "outside object"}}, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &selectTestBody{Reader: bytes.NewReader(tc.data), closed: make(chan struct{})}
			resp := &http.Response{StatusCode: http.StatusOK, Body: body}
			result, err := NewSelectResults(resp, settingsBucket)
			if err != nil {
				t.Fatal(err)
			}
			_, readErr := io.ReadAll(result)
			<-body.closed
			if err := result.Close(); err != nil {
				t.Fatal(err)
			}
			if err := readErr; err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("reading split stream = %v; want %q", err, tc.message)
			}
		})
	}
}

func TestSelectObjectContentPreservesServiceError(t *testing.T) {
	c := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
	})
	result, err := c.SelectObjectContent(t.Context(), settingsBucket, "payload", SelectObjectOptions{})
	if result != nil || ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("select error = %v / %v", result, err)
	}
}

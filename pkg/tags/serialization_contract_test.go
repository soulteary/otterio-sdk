package tags

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestTagsRoundTripXMLAndJSON(t *testing.T) {
	input := map[string]string{"project": "core", "tier": "cold", "remark": ""}
	object, err := MapToObjectTags(input)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := xml.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseObjectXML(bytes.NewReader(raw))
	if err != nil || !reflect.DeepEqual(got.ToMap(), input) {
		t.Fatalf("object tagging = %+v, %v", got, err)
	}
	verifyTagsJSON(t, *got, input)
	if err := got.Set("tier", "hot"); err != nil {
		t.Fatal(err)
	}
	got.Remove("remark")
	tagsCopy := got.ToMap()
	tagsCopy["project"] = "unrelated"
	if want := map[string]string{"project": "core", "tier": "hot"}; !reflect.DeepEqual(got.ToMap(), want) {
		t.Fatalf("mutated object tags = %v, want %v", got.ToMap(), want)
	}
}

func verifyTagsJSON(t *testing.T, tags Tags, input map[string]string) {
	t.Helper()
	raw, err := json.Marshal(tags)
	if err != nil {
		t.Fatal(err)
	}
	var got Tags
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got.ToMap(), input) {
		t.Fatalf("JSON tagging = %+v, %v", got, err)
	}
	if err := json.Unmarshal([]byte(`{"project":13}`), &got); err == nil || !reflect.DeepEqual(got.ToMap(), input) {
		t.Fatalf("invalid JSON changed tags = %v, %v", got.ToMap(), err)
	}
}

func TestTagXMLValidatesLimitsAndDuplicateKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(io.Reader) (*Tags, error)
		body string
		want error
	}{
		{"duplicate keys", ParseObjectXML, "<Tag><Key>a</Key><Value>b</Value></Tag><Tag><Key>a</Key><Value>c</Value></Tag>", errDuplicateTagKey},
		{"invalid name", ParseBucketXML, "<Tag><Key></Key><Value>no</Value></Tag>", errInvalidTagKey},
		{"object limit", ParseObjectXML, repeatedXMLTags(maxObjectTagCount + 1), errTooManyObjectTags},
		{"bucket limit", ParseBucketXML, repeatedXMLTags(maxTagCount + 1), errTooManyTags},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.read(strings.NewReader("<Tagging><TagSet>" + tc.body + "</TagSet></Tagging>"))
			if got != nil || !errors.Is(err, tc.want) {
				t.Fatalf("invalid XML = %+v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func repeatedXMLTags(count int) string {
	var body strings.Builder
	for i := range count {
		_, _ = fmt.Fprintf(&body, "<Tag><Key>tag%d</Key><Value>x</Value></Tag>", i)
	}
	return body.String()
}

func TestBucketTagsAllowLargerSetsThanObjectTags(t *testing.T) {
	tags := make(map[string]string)
	for i := range maxObjectTagCount + 1 {
		tags[fmt.Sprintf("key%d", i)] = "value"
	}
	if _, err := MapToObjectTags(tags); !errors.Is(err, errTooManyObjectTags) {
		t.Fatalf("object tag limit error = %v", err)
	}
	bucket, err := MapToBucketTags(tags)
	if err != nil || bucket.Count() != len(tags) {
		t.Fatalf("bucket tags = %v, %v", bucket, err)
	}
}

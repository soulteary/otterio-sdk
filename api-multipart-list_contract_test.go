package minio

import (
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestIncompleteUploadsFollowBothMarkers(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || !q.Has("uploads") || q.Get("prefix") != "reports/" ||
			q.Get("delimiter") != "/" || q.Get("encoding-type") != "url" {
			t.Errorf("list request = %s %s", r.Method, r.URL)
		}
		if q.Get("key-marker") == "" {
			io.WriteString(w, `<ListMultipartUploadsResult><EncodingType>url</EncodingType>
<Upload><Key>reports%2Ftwo%2Bwords</Key><UploadId>u1</UploadId></Upload>
<CommonPrefixes><Prefix>reports%2Ffolder%2F</Prefix></CommonPrefixes>
<IsTruncated>true</IsTruncated><NextKeyMarker>reports%2Ftwo%2Bwords</NextKeyMarker>
<NextUploadIdMarker>u%2B1</NextUploadIdMarker></ListMultipartUploadsResult>`)
			return
		}
		if q.Get("key-marker") != "reports/two+words" || q.Get("upload-id-marker") != "u+1" {
			t.Errorf("next page markers = %s", q.Encode())
		}
		io.WriteString(w, `<ListMultipartUploadsResult><Upload><Key>reports/other</Key><UploadId>u2</UploadId></Upload>
<IsTruncated>false</IsTruncated></ListMultipartUploadsResult>`)
	})
	var got []string
	for object := range client.ListIncompleteUploads(t.Context(), settingsBucket, "reports/", false) {
		if object.Err != nil {
			t.Fatal(object.Err)
		}
		got = append(got, object.Key+"="+object.UploadID)
	}
	if want := []string{"reports/two+words=u1", "reports/folder/=", "reports/other=u2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("list = %v, want %v", got, want)
	}
}

func TestIncompleteUploadDecodingRejectsInvalidEscape(t *testing.T) {
	for _, element := range []string{
		"<NextKeyMarker>%invalid</NextKeyMarker>",
		"<NextUploadIdMarker>%invalid</NextUploadIdMarker>",
		"<Upload><Key>%invalid</Key></Upload>",
		"<CommonPrefixes><Prefix>%invalid</Prefix></CommonPrefixes>",
	} {
		t.Run(element, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("max-uploads") != "5" {
					t.Errorf("list limit missing: %s", r.URL)
				}
				fmt.Fprintf(w, "<ListMultipartUploadsResult><EncodingType>url</EncodingType>%s</ListMultipartUploadsResult>", element)
			})
			if _, err := client.listMultipartUploadsQuery(t.Context(), settingsBucket, "", "", "", "", 5); err == nil {
				t.Error("malformed encoded name was accepted")
			}
		})
	}
}

func TestMultipartPartsFollowPartMarker(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/"+settingsBucket+"/report+2026" ||
			q.Get("uploadId") != "multipart+id" || q.Get("max-parts") != "1000" {
			t.Errorf("parts request = %s %s", r.Method, r.URL)
		}
		switch q.Get("part-number-marker") {
		case "0":
			io.WriteString(w, `<ListPartsResult><Part><PartNumber>2</PartNumber><ETag>"second"</ETag><Size>512</Size></Part>
<IsTruncated>true</IsTruncated><NextPartNumberMarker>2</NextPartNumberMarker></ListPartsResult>`)
		case "2":
			io.WriteString(w, `<ListPartsResult><Part><PartNumber>4</PartNumber><ETag>"fourth"</ETag><Size>37</Size></Part>
<IsTruncated>false</IsTruncated></ListPartsResult>`)
		default:
			t.Errorf("unexpected parts marker: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	parts, err := client.listObjectParts(t.Context(), settingsBucket, "report+2026", "multipart+id")
	if err != nil || len(parts) != 2 || parts[2].ETag != "second" || parts[4].ETag != "fourth" || parts[4].Size != 37 {
		t.Fatalf("uploaded parts = %+v, %v", parts, err)
	}
}

func TestRemoveIncompleteUploadOnlyAbortsMatchingKeys(t *testing.T) {
	deleted := make(chan string, 3)
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			if !q.Has("uploads") || !q.Has("delimiter") || q.Get("delimiter") != "" || q.Get("prefix") != "archive/report" {
				t.Errorf("upload search = %s", r.URL)
			}
			io.WriteString(w, `<ListMultipartUploadsResult>
<Upload><Key>archive/report</Key><UploadId>first</UploadId></Upload>
<Upload><Key>archive/report.csv</Key><UploadId>unrelated</UploadId></Upload>
<Upload><Key>archive/report</Key><UploadId>second</UploadId></Upload></ListMultipartUploadsResult>`)
		case http.MethodDelete:
			if !strings.HasSuffix(r.URL.Path, "/archive/report") {
				t.Errorf("abort matched a different object: %s", r.URL)
			}
			deleted <- r.URL.Query().Get("uploadId")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	if err := client.RemoveIncompleteUpload(t.Context(), settingsBucket, "archive/report"); err != nil {
		t.Fatal(err)
	}
	close(deleted)
	var got []string
	for id := range deleted {
		got = append(got, id)
	}
	if want := []string{"first", "second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("aborted uploads = %v, want %v", got, want)
	}
}

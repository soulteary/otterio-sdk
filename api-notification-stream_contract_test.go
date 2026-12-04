package minio

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/notification"
)

func TestBucketNotificationStreamsEventsAndIgnoresPings(t *testing.T) {
	events := []string{"s3:ObjectCreated:*", "s3:ObjectRemoved:*"}
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/"+settingsBucket+"/" || q.Get("prefix") != "archive/" ||
			q.Get("suffix") != ".log" || q.Get("ping") != "10" || !reflect.DeepEqual(q["events"], events) {
			t.Errorf("subscribe request = %s %s", r.Method, r.URL)
		}
		io.WriteString(w, "{}\n"+`{"Records":[{"eventName":"s3:ObjectCreated:Put","s3":{"object":{"key":"archive/item.log"}}}]}`+"\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ch := client.ListenBucketNotification(ctx, settingsBucket, "archive/", ".log", events)
	info := receiveNotification(ctx, t, ch)
	cancel()
	if info.Err != nil || len(info.Records) != 1 || info.Records[0].EventName != "s3:ObjectCreated:Put" ||
		info.Records[0].S3.Object.Key != "archive/item.log" {
		t.Fatalf("notification = %+v", info)
	}
	waitForNotificationClose(t, ch)
}

func waitForNotificationClose(t *testing.T, ch <-chan notification.Info) {
	t.Helper()
	closed := time.NewTimer(4 * time.Second)
	defer closed.Stop()
	for {
		select {
		case next, open := <-ch:
			if !open {
				return
			}
			if !errors.Is(next.Err, context.Canceled) {
				t.Fatalf("unexpected event after cancellation: %+v", next)
			}
		case <-closed.C:
			t.Fatal("notification channel remained open after cancellation")
		}
	}
}

func receiveNotification(ctx context.Context, t *testing.T, ch <-chan notification.Info) notification.Info {
	t.Helper()
	select {
	case event, open := <-ch:
		if !open {
			t.Fatal("notification channel closed without an event")
		}
		return event
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return notification.Info{}
	}
}

func TestBucketNotificationReportsServerAndDecodeErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"remote error", 403, "<Error><Code>AccessDenied</Code><Message>no access</Message></Error>", "no access"},
		{"invalid JSON", 200, "{oops}\n", "invalid character"},
		{"oversize frame", 200, strings.Repeat(" ", 4<<20+1), "token too long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ch := client.ListenNotification(ctx, "", "", nil)
			got := receiveNotification(ctx, t, ch)
			if got.Err == nil || !strings.Contains(got.Err.Error(), tc.want) {
				t.Fatalf("notification error = %v, want %q", got.Err, tc.want)
			}
			cancel()
			waitForNotificationClose(t, ch)
		})
	}
}

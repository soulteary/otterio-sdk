package minio

import (
	"context"
	"net/http"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/notification"
	"github.com/soulteary/otterio-sdk/v7/pkg/sse"
)

type bucketMetadataOperation func(context.Context, *Client, string) error

func invalidBucketMetadataCalls() map[string]bucketMetadataOperation {
	return map[string]bucketMetadataOperation{
		"read encryption": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketEncryption(ctx, bucket)
			return err
		},
		"write encryption": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketEncryption(ctx, bucket, sse.NewConfigurationSSES3())
		},
		"remove encryption": func(ctx context.Context, c *Client, bucket string) error {
			return c.RemoveBucketEncryption(ctx, bucket)
		},
		"read lifecycle": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketLifecycle(ctx, bucket)
			return err
		},
		"remove lifecycle": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketLifecycle(ctx, bucket, nil)
		},
		"read versioning": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketVersioning(ctx, bucket)
			return err
		},
		"write versioning": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketVersioning(ctx, bucket, BucketVersioningConfiguration{Status: "Enabled"})
		},
		"read policy": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketPolicy(ctx, bucket)
			return err
		},
		"write policy": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketPolicy(ctx, bucket, "{}")
		},
		"read tags": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketTagging(ctx, bucket)
			return err
		},
		"remove tags": func(ctx context.Context, c *Client, bucket string) error { return c.RemoveBucketTagging(ctx, bucket) },
		"read notifications": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketNotification(ctx, bucket)
			return err
		},
		"write notifications": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketNotification(ctx, bucket, notification.Configuration{})
		},
		"read CORS": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketCors(ctx, bucket)
			return err
		},
		"remove CORS": func(ctx context.Context, c *Client, bucket string) error {
			return c.SetBucketCors(ctx, bucket, nil)
		},
		"read replication": func(ctx context.Context, c *Client, bucket string) error {
			_, err := c.GetBucketReplication(ctx, bucket)
			return err
		},
	}
}

func TestBucketMetadataRejectsInvalidNamesBeforeSendingRequest(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid bucket sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for name, call := range invalidBucketMetadataCalls() {
		t.Run(name, func(t *testing.T) {
			if err := call(t.Context(), client, "invalid bucket"); err == nil {
				t.Error("invalid bucket name accepted")
			}
		})
	}
}

type objectMetadataOperation func(context.Context, *Client, string, string) error

func invalidObjectMetadataCalls() map[string]objectMetadataOperation {
	return map[string]objectMetadataOperation{
		"stat": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.StatObject(ctx, b, k, StatObjectOptions{})
			return err
		},
		"get": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.GetObject(ctx, b, k, GetObjectOptions{})
			return err
		},
		"get attributes": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.GetObjectAttributes(ctx, b, k, ObjectAttributesOptions{})
			return err
		},
		"restore": func(ctx context.Context, c *Client, b, k string) error {
			return c.RestoreObject(ctx, b, k, "", RestoreRequest{})
		},
		"read retention": func(ctx context.Context, c *Client, b, k string) error {
			_, _, err := c.GetObjectRetention(ctx, b, k, "")
			return err
		},
		"write retention": func(ctx context.Context, c *Client, b, k string) error {
			return c.PutObjectRetention(ctx, b, k, PutObjectRetentionOptions{})
		},
		"read legal hold": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.GetObjectLegalHold(ctx, b, k, GetObjectLegalHoldOptions{})
			return err
		},
		"write legal hold": func(ctx context.Context, c *Client, b, k string) error {
			enabled := LegalHoldEnabled
			return c.PutObjectLegalHold(ctx, b, k, PutObjectLegalHoldOptions{Status: &enabled})
		},
		"read annotation": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.GetObjectAnnotation(ctx, b, k, "test", GetObjectAnnotationOptions{})
			return err
		},
		"list annotations": func(ctx context.Context, c *Client, b, k string) error {
			_, err := c.ListObjectAnnotations(ctx, b, k, ListObjectAnnotationsOptions{})
			return err
		},
		"remove annotation": func(ctx context.Context, c *Client, b, k string) error {
			return c.RemoveObjectAnnotation(ctx, b, k, "test", RemoveObjectAnnotationOptions{})
		},
		"remove object": func(ctx context.Context, c *Client, b, k string) error {
			return c.RemoveObject(ctx, b, k, RemoveObjectOptions{})
		},
	}
}

func TestObjectMetadataRejectsInvalidNamesBeforeSendingRequest(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid object sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for name, call := range invalidObjectMetadataCalls() {
		t.Run(name, func(t *testing.T) {
			if err := call(t.Context(), client, "invalid bucket", annotationObject); err == nil {
				t.Error("invalid bucket name accepted")
			}
			if err := call(t.Context(), client, settingsBucket, ""); err == nil {
				t.Error("empty object name accepted")
			}
		})
	}
}

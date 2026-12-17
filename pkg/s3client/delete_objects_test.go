package s3client

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type deleteRequestBody struct {
	Objects []struct {
		Key string `xml:"Key"`
	} `xml:"Object"`
	Quiet bool `xml:"Quiet"`
}

func newTestAWSClient(t *testing.T, handler http.HandlerFunc) *AWSClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	return &AWSClient{
		client: s3.New(s3.Options{
			Region:       "us-east-1",
			BaseEndpoint: aws.String(server.URL),
			UsePathStyle: true,
			Credentials:  aws.AnonymousCredentials{},
		}),
	}
}

func TestAWSClientDeleteObjects(t *testing.T) {
	var got deleteRequestBody
	var gotPath, gotQuery string
	var hasChecksum bool

	client := newTestAWSClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		// S3 rejects DeleteObjects without Content-MD5 or a checksum header.
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-amz-checksum-") || strings.EqualFold(name, "Content-MD5") {
				hasChecksum = true
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read body: %v", err)
		}
		if err := xml.Unmarshal(body, &got); err != nil {
			t.Errorf("failed to parse body %q: %v", body, err)
		}

		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Error><Key>prefix/b.json</Key><Code>AccessDenied</Code><Message>Access Denied</Message></Error>
</DeleteResult>`)
	})

	result, err := client.DeleteObjects(context.Background(), &DeleteObjectsRequest{
		Bucket: "bucket",
		Keys:   []string{"prefix/a.json", "prefix/b.json"},
	})
	if err != nil {
		t.Fatalf("DeleteObjects returned error: %v", err)
	}

	if gotPath != "/bucket" || !strings.Contains(gotQuery, "delete") {
		t.Errorf("request = %s?%s, want /bucket?delete", gotPath, gotQuery)
	}
	if !hasChecksum {
		t.Error("request has no checksum header")
	}
	if !got.Quiet {
		t.Error("request is not in quiet mode")
	}
	var keys []string
	for _, o := range got.Objects {
		keys = append(keys, o.Key)
	}
	if strings.Join(keys, ",") != "prefix/a.json,prefix/b.json" {
		t.Errorf("request keys = %v", keys)
	}

	want := []DeleteObjectError{{Key: "prefix/b.json", Code: "AccessDenied", Message: "Access Denied"}}
	if fmt.Sprint(result.Errors) != fmt.Sprint(want) {
		t.Errorf("errors = %+v, want %+v", result.Errors, want)
	}
}

func TestAWSClientDeleteObjects_TooManyKeys(t *testing.T) {
	called := false
	client := newTestAWSClient(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
	})

	keys := make([]string, MaxDeleteObjectsKeys+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("key-%d", i)
	}
	if _, err := client.DeleteObjects(context.Background(), &DeleteObjectsRequest{Bucket: "bucket", Keys: keys}); err == nil {
		t.Error("expected an error for too many keys")
	}
	if called {
		t.Error("request was sent for too many keys")
	}
}

func TestAWSClientDeleteObjects_NoKeys(t *testing.T) {
	called := false
	client := newTestAWSClient(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
	})

	result, err := client.DeleteObjects(context.Background(), &DeleteObjectsRequest{Bucket: "bucket"})
	if err != nil || len(result.Errors) != 0 {
		t.Errorf("got (%+v, %v), want empty result", result, err)
	}
	if called {
		t.Error("request was sent for no keys")
	}
}

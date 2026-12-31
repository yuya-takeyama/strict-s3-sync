package s3client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
)

func TestAWSClientPutObject_Headers(t *testing.T) {
	tests := []struct {
		name         string
		size         int
		contentType  string
		cacheControl string
		// wantRequest is the request that carries the object's headers.
		wantRequest string
	}{
		{"simple", 5, "application/rss+xml; charset=utf-8", "no-cache", "PUT"},
		// The upload manager sends a body that fits in one part with a single PutObject.
		{"upload manager, one part", MultipartThreshold, "video/mp4", "no-cache", "PUT"},
		{"upload manager, multipart", DefaultPartSize + 1, "video/mp4", "no-cache", "POST uploads"},
		{"simple without Cache-Control", 5, "text/plain", "", "PUT"},
		{"multipart without Cache-Control", DefaultPartSize + 1, "video/mp4", "", "POST uploads"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			requests := make(map[string]http.Header)

			client := newTestAWSClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)

				query := r.URL.Query()
				name := r.Method
				if query.Has("uploads") {
					name += " uploads"
				} else if query.Has("partNumber") {
					name += " part"
				}
				mu.Lock()
				requests[name] = r.Header.Clone()
				mu.Unlock()

				switch {
				case query.Has("uploads"):
					fmt.Fprint(w, `<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>key</Key><UploadId>id</UploadId></InitiateMultipartUploadResult>`)
				case r.Method == http.MethodPost:
					fmt.Fprint(w, `<CompleteMultipartUploadResult><Bucket>bucket</Bucket><Key>key</Key><ETag>"etag"</ETag></CompleteMultipartUploadResult>`)
				default:
					w.Header().Set("ETag", `"etag"`)
				}
			})

			err := client.PutObject(context.Background(), &PutObjectRequest{
				Bucket:       "bucket",
				Key:          "key",
				Body:         bytes.NewReader(make([]byte, tt.size)),
				Size:         int64(tt.size),
				ContentType:  tt.contentType,
				CacheControl: tt.cacheControl,
			})
			if err != nil {
				t.Fatalf("PutObject returned error: %v", err)
			}

			header, ok := requests[tt.wantRequest]
			if !ok {
				t.Fatalf("no %q request was sent: %v", tt.wantRequest, requests)
			}
			if got := header.Get("Content-Type"); got != tt.contentType {
				t.Errorf("Content-Type = %q, want %q", got, tt.contentType)
			}
			if got, sent := header.Get("Cache-Control"), len(header.Values("Cache-Control")) > 0; got != tt.cacheControl || sent != (tt.cacheControl != "") {
				t.Errorf("Cache-Control = %q (sent: %v), want %q", got, sent, tt.cacheControl)
			}
		})
	}
}

func TestAWSClientHeadObject_Headers(t *testing.T) {
	client := newTestAWSClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Length", "5")
		w.Header().Set("x-amz-checksum-crc64nvme", "checksum")
	})

	got, err := client.HeadObject(context.Background(), &HeadObjectRequest{Bucket: "bucket", Key: "key"})
	if err != nil {
		t.Fatalf("HeadObject returned error: %v", err)
	}

	want := ObjectInfo{
		Size:         5,
		Checksum:     "checksum",
		ContentType:  "application/rss+xml; charset=utf-8",
		CacheControl: "no-cache",
	}
	if *got != want {
		t.Errorf("HeadObject = %+v, want %+v", *got, want)
	}
}

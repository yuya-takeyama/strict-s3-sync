package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/yuya-takeyama/strict-s3-sync/pkg/planner"
	"github.com/yuya-takeyama/strict-s3-sync/pkg/s3client"
)

type mockS3Client struct {
	mu                sync.Mutex
	putRequests       []*s3client.PutObjectRequest
	deleteRequests    []*s3client.DeleteObjectsRequest
	deleteObjectsFunc func(req *s3client.DeleteObjectsRequest) (*s3client.DeleteObjectsResult, error)
}

func (m *mockS3Client) ListObjects(ctx context.Context, req *s3client.ListObjectsRequest) ([]s3client.ItemMetadata, error) {
	return nil, fmt.Errorf("ListObjects not implemented")
}

func (m *mockS3Client) HeadObject(ctx context.Context, req *s3client.HeadObjectRequest) (*s3client.ObjectInfo, error) {
	return nil, fmt.Errorf("HeadObject not implemented")
}

func (m *mockS3Client) PutObject(ctx context.Context, req *s3client.PutObjectRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putRequests = append(m.putRequests, req)
	return nil
}

func (m *mockS3Client) DeleteObjects(ctx context.Context, req *s3client.DeleteObjectsRequest) (*s3client.DeleteObjectsResult, error) {
	m.mu.Lock()
	m.deleteRequests = append(m.deleteRequests, req)
	m.mu.Unlock()

	if len(req.Keys) > s3client.MaxDeleteObjectsKeys {
		return nil, fmt.Errorf("too many keys: %d", len(req.Keys))
	}
	if m.deleteObjectsFunc != nil {
		return m.deleteObjectsFunc(req)
	}
	return &s3client.DeleteObjectsResult{}, nil
}

type errorLog struct {
	operation string
	path      string
	err       error
}

type mockLogger struct {
	mu      sync.Mutex
	uploads []string
	deletes []string
	errors  []errorLog
}

func (l *mockLogger) Upload(localPath, s3Path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.uploads = append(l.uploads, s3Path)
}

func (l *mockLogger) Delete(s3Path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deletes = append(l.deletes, s3Path)
}

func (l *mockLogger) Error(operation, path string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, errorLog{operation, path, err})
}

func (l *mockLogger) Debug(message string) {}

func deleteItems(bucket string, n int) []planner.Item {
	items := make([]planner.Item, n)
	for i := range items {
		items[i] = planner.Item{
			Action: planner.ActionDelete,
			Bucket: bucket,
			Key:    fmt.Sprintf("prefix/file-%05d.json", i),
			Reason: "deleted locally",
		}
	}
	return items
}

func assertResultsMatchItems(t *testing.T, items []planner.Item, results []Result) {
	t.Helper()
	if len(results) != len(items) {
		t.Fatalf("got %d results, want %d", len(results), len(items))
	}
	for i := range items {
		if results[i].Item != items[i] {
			t.Errorf("results[%d].Item = %+v, want %+v", i, results[i].Item, items[i])
		}
	}
}

func TestExecute_DeletesInBatchesOfMaxKeys(t *testing.T) {
	client := &mockS3Client{}
	log := &mockLogger{}
	items := deleteItems("bucket", 2500)

	results := NewExecutor(client, log, 4).Execute(context.Background(), items)

	assertResultsMatchItems(t, items, results)
	for i, r := range results {
		if r.Error != nil {
			t.Errorf("results[%d].Error = %v, want nil", i, r.Error)
		}
	}

	var sizes []int
	deletedKeys := make(map[string]int)
	for _, req := range client.deleteRequests {
		if req.Bucket != "bucket" {
			t.Errorf("request bucket = %q, want %q", req.Bucket, "bucket")
		}
		sizes = append(sizes, len(req.Keys))
		for _, key := range req.Keys {
			deletedKeys[key]++
		}
	}
	sort.Ints(sizes)
	if fmt.Sprint(sizes) != "[500 1000 1000]" {
		t.Errorf("batch sizes = %v, want [500 1000 1000]", sizes)
	}
	for _, item := range items {
		if deletedKeys[item.Key] != 1 {
			t.Errorf("key %s sent %d times, want 1", item.Key, deletedKeys[item.Key])
		}
	}

	if len(log.deletes) != len(items) {
		t.Errorf("logged %d deletes, want %d", len(log.deletes), len(items))
	}
	if len(log.errors) != 0 {
		t.Errorf("logged errors %v, want none", log.errors)
	}
}

func TestExecute_DeleteSomeKeysFail(t *testing.T) {
	client := &mockS3Client{
		deleteObjectsFunc: func(req *s3client.DeleteObjectsRequest) (*s3client.DeleteObjectsResult, error) {
			return &s3client.DeleteObjectsResult{
				Errors: []s3client.DeleteObjectError{
					{Key: "prefix/file-00001.json", Code: "AccessDenied", Message: "Access Denied"},
				},
			}, nil
		},
	}
	log := &mockLogger{}
	items := deleteItems("bucket", 3)

	results := NewExecutor(client, log, 4).Execute(context.Background(), items)

	assertResultsMatchItems(t, items, results)
	if results[0].Error != nil || results[2].Error != nil {
		t.Errorf("successful keys got errors: %v, %v", results[0].Error, results[2].Error)
	}
	if results[1].Error == nil {
		t.Fatal("failed key got no error")
	}
	if got, want := results[1].Error.Error(), "failed to delete: AccessDenied: Access Denied"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}

	if len(client.deleteRequests) != 1 {
		t.Errorf("sent %d DeleteObjects requests, want 1", len(client.deleteRequests))
	}
	if len(log.deletes) != 3 {
		t.Errorf("logged %d deletes, want 3", len(log.deletes))
	}
	if len(log.errors) != 1 {
		t.Fatalf("logged %d errors, want 1", len(log.errors))
	}
	if log.errors[0].operation != "delete" || log.errors[0].path != "bucket/prefix/file-00001.json" {
		t.Errorf("error log = %+v, want delete of bucket/prefix/file-00001.json", log.errors[0])
	}
}

func TestExecute_DeleteRequestFails(t *testing.T) {
	requestErr := errors.New("request failed")
	client := &mockS3Client{
		deleteObjectsFunc: func(req *s3client.DeleteObjectsRequest) (*s3client.DeleteObjectsResult, error) {
			return nil, requestErr
		},
	}
	log := &mockLogger{}
	items := deleteItems("bucket", 3)

	results := NewExecutor(client, log, 4).Execute(context.Background(), items)

	assertResultsMatchItems(t, items, results)
	for i, r := range results {
		if !errors.Is(r.Error, requestErr) {
			t.Errorf("results[%d].Error = %v, want to wrap %v", i, r.Error, requestErr)
		}
	}
	if len(log.errors) != 3 {
		t.Errorf("logged %d errors, want 3", len(log.errors))
	}
}

func TestExecute_DeletesGroupedByBucket(t *testing.T) {
	client := &mockS3Client{}
	log := &mockLogger{}
	items := []planner.Item{
		{Action: planner.ActionDelete, Bucket: "a", Key: "1"},
		{Action: planner.ActionDelete, Bucket: "b", Key: "2"},
		{Action: planner.ActionDelete, Bucket: "a", Key: "3"},
	}

	results := NewExecutor(client, log, 4).Execute(context.Background(), items)

	assertResultsMatchItems(t, items, results)
	got := make(map[string]string)
	for _, req := range client.deleteRequests {
		got[req.Bucket] = strings.Join(req.Keys, ",")
	}
	want := map[string]string{"a": "1,3", "b": "2"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("keys by bucket = %v, want %v", got, want)
	}
}

func TestExecute_UploadsAndDeletes(t *testing.T) {
	dir := t.TempDir()
	localPath := filepath.Join(dir, "index.html")
	if err := os.WriteFile(localPath, []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}

	client := &mockS3Client{}
	log := &mockLogger{}
	items := []planner.Item{
		{Action: planner.ActionDelete, Bucket: "bucket", Key: "old.json"},
		{Action: planner.ActionUpload, LocalPath: localPath, Bucket: "bucket", Key: "index.html", Size: 13, Reason: "new file"},
		{Action: planner.ActionSkip, LocalPath: localPath, Bucket: "bucket", Key: "same.html"},
	}

	results := NewExecutor(client, log, 4).Execute(context.Background(), items)

	assertResultsMatchItems(t, items, results)
	for i, r := range results {
		if r.Error != nil {
			t.Errorf("results[%d].Error = %v, want nil", i, r.Error)
		}
	}
	if len(client.putRequests) != 1 || client.putRequests[0].Key != "index.html" {
		t.Errorf("put requests = %+v, want one for index.html", client.putRequests)
	}
	if len(client.deleteRequests) != 1 || strings.Join(client.deleteRequests[0].Keys, ",") != "old.json" {
		t.Errorf("delete requests = %+v, want one for old.json", client.deleteRequests)
	}
	if fmt.Sprint(log.uploads) != "[s3://bucket/index.html]" {
		t.Errorf("upload logs = %v", log.uploads)
	}
	if fmt.Sprint(log.deletes) != "[s3://bucket/old.json]" {
		t.Errorf("delete logs = %v", log.deletes)
	}
}

func TestExecute_UploadHeaders(t *testing.T) {
	tests := []struct {
		name      string
		file      string
		headers   planner.ObjectHeaders
		wantType  string
		wantCache string
	}{
		{"given", "index.xml", planner.ObjectHeaders{ContentType: "application/rss+xml", CacheControl: "no-cache"}, "application/rss+xml", "no-cache"},
		{"type falls back to the extension", "index.html", planner.ObjectHeaders{CacheControl: "no-cache"}, "text/html; charset=utf-8", "no-cache"},
		{"unset", "index.html", planner.ObjectHeaders{}, "text/html; charset=utf-8", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			localPath := filepath.Join(t.TempDir(), tt.file)
			if err := os.WriteFile(localPath, []byte("hello"), 0o600); err != nil {
				t.Fatal(err)
			}

			client := &mockS3Client{}
			results := NewExecutor(client, &mockLogger{}, 1).Execute(context.Background(), []planner.Item{{
				Action:    planner.ActionUpload,
				LocalPath: localPath,
				Bucket:    "bucket",
				Key:       tt.file,
				Size:      5,
				Headers:   tt.headers,
			}})
			if results[0].Error != nil {
				t.Fatalf("upload failed: %v", results[0].Error)
			}

			got := client.putRequests[0]
			if got.ContentType != tt.wantType {
				t.Errorf("ContentType = %q, want %q", got.ContentType, tt.wantType)
			}
			if got.CacheControl != tt.wantCache {
				t.Errorf("CacheControl = %q, want %q", got.CacheControl, tt.wantCache)
			}
		})
	}
}

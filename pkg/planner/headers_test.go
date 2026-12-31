package planner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yuya-takeyama/strict-s3-sync/pkg/s3client"
)

// writeFiles creates files with the content "hello" (5 bytes) and returns their directory.
func writeFiles(t *testing.T, paths ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, p := range paths {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// bucketWith returns a client for a bucket that holds the given objects.
func bucketWith(objects map[string]s3client.ObjectInfo) *mockS3Client {
	return &mockS3Client{
		listObjectsFunc: func(ctx context.Context, req *s3client.ListObjectsRequest) ([]s3client.ItemMetadata, error) {
			var items []s3client.ItemMetadata
			for path, info := range objects {
				items = append(items, s3client.ItemMetadata{Path: path, Size: info.Size})
			}
			return items, nil
		},
		headObjectFunc: func(ctx context.Context, req *s3client.HeadObjectRequest) (*s3client.ObjectInfo, error) {
			info, ok := objects[strings.TrimPrefix(req.Key, "prefix/")]
			if !ok {
				return nil, errors.New("not found")
			}
			return &info, nil
		},
	}
}

func planWith(t *testing.T, client s3client.Client, dir string, opts Options) ([]Item, error) {
	t.Helper()
	return NewFSToS3Planner(client, &mockLogger{}).Plan(
		context.Background(),
		Source{Type: SourceTypeFileSystem, Path: dir},
		Destination{Type: DestTypeS3, Path: "s3://bucket/prefix/"},
		opts,
	)
}

func TestPlan_Headers(t *testing.T) {
	dir := writeFiles(t, "a.txt")
	checksum, err := calculateFileChecksum(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}

	both := ObjectHeaders{ContentType: "text/plain", CacheControl: "no-cache"}
	onlyCache := ObjectHeaders{CacheControl: "no-cache"}
	onlyType := ObjectHeaders{ContentType: "text/plain"}

	tests := []struct {
		name       string
		object     *s3client.ObjectInfo
		headers    *ObjectHeaders
		wantAction Action
		wantReason string
	}{
		{"same content and headers", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/plain", CacheControl: "no-cache"}, &both, ActionSkip, "unchanged"},
		{"Cache-Control differs", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/plain", CacheControl: "max-age=60"}, &both, ActionUpload, "headers differ"},
		{"Cache-Control is missing", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/plain"}, &both, ActionUpload, "headers differ"},
		{"Content-Type differs", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/html", CacheControl: "no-cache"}, &both, ActionUpload, "headers differ"},
		{"content and headers differ", &s3client.ObjectInfo{Size: 5, Checksum: "other", ContentType: "text/html"}, &both, ActionUpload, "checksum differs"},
		{"unspecified Content-Type is not compared", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "binary/octet-stream", CacheControl: "no-cache"}, &onlyCache, ActionSkip, "unchanged"},
		{"unspecified Cache-Control is not compared", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/plain", CacheControl: "max-age=60"}, &onlyType, ActionSkip, "unchanged"},
		{"no Headers option", &s3client.ObjectInfo{Size: 5, Checksum: checksum, ContentType: "text/html", CacheControl: "max-age=60"}, nil, ActionSkip, "unchanged"},
		{"new file", nil, &both, ActionUpload, "new file"},
		{"size differs", &s3client.ObjectInfo{Size: 6}, &both, ActionUpload, "size differs"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects := map[string]s3client.ObjectInfo{}
			if tt.object != nil {
				objects["a.txt"] = *tt.object
			}
			opts := Options{}
			want := Item{
				Action:    tt.wantAction,
				LocalPath: filepath.Join(dir, "a.txt"),
				Bucket:    "bucket",
				Key:       "prefix/a.txt",
				Size:      5,
				Reason:    tt.wantReason,
			}
			if tt.headers != nil {
				opts.Headers = func(string) (ObjectHeaders, error) { return *tt.headers, nil }
				want.Headers = *tt.headers
			}
			if tt.wantAction == ActionUpload {
				want.Checksum = checksum
			}

			items, err := planWith(t, bucketWith(objects), dir, opts)
			if err != nil {
				t.Fatalf("Plan returned error: %v", err)
			}
			if len(items) != 1 || items[0] != want {
				t.Errorf("items = %+v, want [%+v]", items, want)
			}
		})
	}
}

func TestPlan_HeadersError(t *testing.T) {
	errUnknown := errors.New("unknown file")
	_, err := planWith(t, bucketWith(nil), writeFiles(t, "feed/index.xml"), Options{
		Headers: func(string) (ObjectHeaders, error) { return ObjectHeaders{}, errUnknown },
	})
	if !errors.Is(err, errUnknown) {
		t.Fatalf("err = %v, want it to wrap %v", err, errUnknown)
	}
	if !strings.Contains(err.Error(), "feed/index.xml") {
		t.Errorf("err = %q, want it to name the file", err)
	}
}

func TestPlan_HeadersPaths(t *testing.T) {
	var paths []string
	_, err := planWith(t,
		bucketWith(map[string]s3client.ObjectInfo{"old.txt": {Size: 5}}),
		writeFiles(t, "a.txt", "feed/index.xml", "skip.tmp"),
		Options{
			DeleteEnabled: true,
			Excludes:      []string{"*.tmp"},
			Headers: func(path string) (ObjectHeaders, error) {
				paths = append(paths, path)
				return ObjectHeaders{}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("Plan returned error: %v", err)
	}
	// Neither the excluded file nor the object to delete is asked for.
	if want := []string{"a.txt", "feed/index.xml"}; !slices.Equal(paths, want) {
		t.Errorf("Headers was called for %v, want %v", paths, want)
	}
}

func TestPlan_HeadersTrimmed(t *testing.T) {
	dir := writeFiles(t, "a.txt")
	checksum, err := calculateFileChecksum(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}

	// HTTP drops the surrounding spaces, so S3 returns the values without them.
	items, err := planWith(t, bucketWith(map[string]s3client.ObjectInfo{
		"a.txt": {Size: 5, Checksum: checksum, ContentType: "text/plain", CacheControl: "no-cache"},
	}), dir, Options{
		Headers: func(string) (ObjectHeaders, error) {
			return ObjectHeaders{ContentType: " text/plain", CacheControl: "no-cache "}, nil
		},
	})
	if err != nil {
		t.Fatalf("Plan returned error: %v", err)
	}
	want := ObjectHeaders{ContentType: "text/plain", CacheControl: "no-cache"}
	if len(items) != 1 || items[0].Action != ActionSkip || items[0].Headers != want {
		t.Errorf("items = %+v, want one skipped item with headers %+v", items, want)
	}
}

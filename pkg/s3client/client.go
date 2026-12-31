package s3client

import (
	"context"
	"io"
	"time"
)

type ItemMetadata struct {
	Path     string
	Size     int64
	ModTime  time.Time
	Checksum string
}

type Client interface {
	ListObjects(ctx context.Context, req *ListObjectsRequest) ([]ItemMetadata, error)
	HeadObject(ctx context.Context, req *HeadObjectRequest) (*ObjectInfo, error)
	PutObject(ctx context.Context, req *PutObjectRequest) error
	// DeleteObjects deletes up to MaxDeleteObjectsKeys keys in one request.
	// A returned error means the whole request failed. Keys that S3 could not
	// delete are reported in DeleteObjectsResult.Errors.
	DeleteObjects(ctx context.Context, req *DeleteObjectsRequest) (*DeleteObjectsResult, error)
}

// MaxDeleteObjectsKeys is the maximum number of keys S3 accepts in one DeleteObjects request.
const MaxDeleteObjectsKeys = 1000

type ObjectInfo struct {
	Size         int64
	Checksum     string
	ContentType  string
	CacheControl string
}

type ListObjectsRequest struct {
	Bucket string
	Prefix string
}

type HeadObjectRequest struct {
	Bucket string
	Key    string
}

type PutObjectRequest struct {
	Bucket       string
	Key          string
	Body         io.Reader
	Size         int64
	Checksum     string
	ContentType  string
	CacheControl string
}

type DeleteObjectsRequest struct {
	Bucket string
	Keys   []string
}

type DeleteObjectsResult struct {
	// Errors lists the keys that S3 could not delete. Keys not listed here were deleted.
	Errors []DeleteObjectError
}

type DeleteObjectError struct {
	Key     string
	Code    string
	Message string
}

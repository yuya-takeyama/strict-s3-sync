package planner

import (
	"context"
	"time"

	"github.com/yuya-takeyama/strict-s3-sync/pkg/logger"
)

type Planner interface {
	Plan(ctx context.Context, source Source, dest Destination, opts Options) ([]Item, error)
}

type SourceType string
type DestType string

const (
	SourceTypeFileSystem SourceType = "filesystem"
	SourceTypeS3         SourceType = "s3"

	DestTypeFileSystem DestType = "filesystem"
	DestTypeS3         DestType = "s3"
)

type ItemMetadata struct {
	Path     string
	Size     int64
	ModTime  time.Time
	Checksum string
	// Headers are the specified headers of a source file.
	Headers ObjectHeaders
}

type Source struct {
	Type     SourceType
	Path     string
	Metadata []ItemMetadata
}

type Destination struct {
	Type     DestType
	Path     string
	Metadata []ItemMetadata
}

type Options struct {
	DeleteEnabled bool
	Excludes      []string
	Logger        logger.Logger
	// Headers returns the headers of a source file. path is relative to the source
	// directory and separated by "/". Specified headers are sent with uploads, and
	// an object whose stored headers differ from them is uploaded again even if its
	// content is the same. An error stops the plan. If Headers is nil, headers are
	// neither specified nor compared.
	Headers func(path string) (ObjectHeaders, error)
}

type Action string

const (
	ActionUpload Action = "upload"
	ActionDelete Action = "delete"
	ActionSkip   Action = "skip"
)

// ObjectHeaders are the headers stored with an S3 object. An empty field means
// that the header is not specified.
type ObjectHeaders struct {
	ContentType  string
	CacheControl string
}

type Item struct {
	Action    Action
	LocalPath string
	Bucket    string
	Key       string
	Size      int64
	Reason    string
	Checksum  string
	// Headers are sent with the upload. An empty ContentType is guessed from the
	// file extension.
	Headers ObjectHeaders
}

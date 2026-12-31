package s3client

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// trimS3KeyPrefix removes the prefix from an S3 key.
// It expects the prefix to be normalized (without trailing slash).
// The function adds a "/" to the prefix before trimming to handle S3's path structure correctly.
func trimS3KeyPrefix(key, prefix string) string {
	if prefix == "" {
		return key
	}
	return strings.TrimPrefix(key, prefix+"/")
}

const (
	MultipartThreshold       = 8 * 1024 * 1024        // 8MB - AWS CLI default threshold
	MultipartMandatory       = 5 * 1024 * 1024 * 1024 // 5GB - AWS limit
	DefaultPartSize          = 16 * 1024 * 1024       // 16MB
	DefaultUploadConcurrency = 10                     // AWS CLI boto3 default
	MinPartSize              = 5 * 1024 * 1024        // 5MB - S3 minimum part size
	MaxPartSize              = 5 * 1024 * 1024 * 1024 // 5GB - S3 maximum part size
	MaxParts                 = 10000                  // S3 maximum number of parts
)

type AWSClient struct {
	client *s3.Client
}

func NewAWSClient(cfg aws.Config) *AWSClient {
	return &AWSClient{
		client: s3.NewFromConfig(cfg),
	}
}

func (c *AWSClient) ListObjects(ctx context.Context, req *ListObjectsRequest) ([]ItemMetadata, error) {
	var items []ItemMetadata

	paginator := s3.NewListObjectsV2Paginator(c.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(req.Bucket),
		Prefix: aws.String(req.Prefix),
	})

	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list objects: %w", err)
		}

		for _, obj := range page.Contents {
			if obj.Key == nil || obj.Size == nil {
				continue
			}

			key := trimS3KeyPrefix(*obj.Key, req.Prefix)

			items = append(items, ItemMetadata{
				Path:    key,
				Size:    aws.ToInt64(obj.Size),
				ModTime: aws.ToTime(obj.LastModified),
			})
		}
	}

	return items, nil
}

func (c *AWSClient) HeadObject(ctx context.Context, req *HeadObjectRequest) (*ObjectInfo, error) {
	resp, err := c.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket:       aws.String(req.Bucket),
		Key:          aws.String(req.Key),
		ChecksumMode: types.ChecksumModeEnabled,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to head object: %w", err)
	}

	info := &ObjectInfo{
		Size:         aws.ToInt64(resp.ContentLength),
		ContentType:  aws.ToString(resp.ContentType),
		CacheControl: aws.ToString(resp.CacheControl),
	}

	if resp.ChecksumCRC64NVME != nil {
		info.Checksum = *resp.ChecksumCRC64NVME
	}

	return info, nil
}

func (c *AWSClient) PutObject(ctx context.Context, req *PutObjectRequest) error {
	if req.Size >= MultipartThreshold {
		return c.putObjectMultipart(ctx, req)
	}

	return c.putObjectSimple(ctx, req)
}

func (c *AWSClient) putObjectSimple(ctx context.Context, req *PutObjectRequest) error {
	input := &s3.PutObjectInput{
		Bucket:            aws.String(req.Bucket),
		Key:               aws.String(req.Key),
		Body:              req.Body,
		ContentLength:     aws.Int64(req.Size),
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc64nvme,
	}

	if req.ContentType != "" {
		input.ContentType = aws.String(req.ContentType)
	}
	if req.CacheControl != "" {
		input.CacheControl = aws.String(req.CacheControl)
	}

	_, err := c.client.PutObject(ctx, input)
	if err != nil {
		return fmt.Errorf("failed to put object: %w", err)
	}

	return nil
}

func (c *AWSClient) putObjectMultipart(ctx context.Context, req *PutObjectRequest) error {
	partSize := calculatePartSize(req.Size)

	uploader := manager.NewUploader(c.client, func(u *manager.Uploader) {
		u.PartSize = partSize
		u.Concurrency = DefaultUploadConcurrency
	})

	input := &s3.PutObjectInput{
		Bucket:            aws.String(req.Bucket),
		Key:               aws.String(req.Key),
		Body:              req.Body,
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc64nvme,
	}

	if req.ContentType != "" {
		input.ContentType = aws.String(req.ContentType)
	}
	if req.CacheControl != "" {
		input.CacheControl = aws.String(req.CacheControl)
	}

	// Ensure Body is seekable for multipart upload
	if _, ok := req.Body.(io.ReadSeeker); !ok {
		return fmt.Errorf("body must implement io.ReadSeeker for multipart upload")
	}

	_, err := uploader.Upload(ctx, input)
	if err != nil {
		return fmt.Errorf("failed to upload object: %w", err)
	}

	return nil
}

func (c *AWSClient) DeleteObjects(ctx context.Context, req *DeleteObjectsRequest) (*DeleteObjectsResult, error) {
	if len(req.Keys) == 0 {
		return &DeleteObjectsResult{}, nil
	}
	if len(req.Keys) > MaxDeleteObjectsKeys {
		return nil, fmt.Errorf("too many keys for one DeleteObjects request: %d (max %d)", len(req.Keys), MaxDeleteObjectsKeys)
	}

	objects := make([]types.ObjectIdentifier, len(req.Keys))
	for i, key := range req.Keys {
		objects[i] = types.ObjectIdentifier{Key: aws.String(key)}
	}

	// Quiet mode makes S3 return only the keys that failed.
	resp, err := c.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(req.Bucket),
		Delete: &types.Delete{
			Objects: objects,
			Quiet:   aws.Bool(true),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to delete objects: %w", err)
	}

	result := &DeleteObjectsResult{}
	for _, e := range resp.Errors {
		result.Errors = append(result.Errors, DeleteObjectError{
			Key:     aws.ToString(e.Key),
			Code:    aws.ToString(e.Code),
			Message: aws.ToString(e.Message),
		})
	}

	return result, nil
}

func calculatePartSize(fileSize int64) int64 {
	// Calculate minimum part size to stay within 10,000 part limit
	minPartSize := fileSize / MaxParts

	// Round up to nearest MB
	partSize := ((minPartSize / (1024 * 1024)) + 1) * 1024 * 1024

	// Use default if calculated is smaller
	if partSize < DefaultPartSize {
		partSize = DefaultPartSize
	}

	// Ensure minimum 5MB (S3 requirement)
	if partSize < MinPartSize {
		partSize = MinPartSize
	}

	// Cap at 5GB (S3 maximum)
	if partSize > MaxPartSize {
		partSize = MaxPartSize
	}

	return partSize
}

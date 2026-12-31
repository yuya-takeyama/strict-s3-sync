package executor

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/yuya-takeyama/strict-s3-sync/pkg/logger"
	"github.com/yuya-takeyama/strict-s3-sync/pkg/planner"
	"github.com/yuya-takeyama/strict-s3-sync/pkg/s3client"
)

type Executor struct {
	client      s3client.Client
	logger      logger.Logger
	concurrency int
}

func NewExecutor(client s3client.Client, logger logger.Logger, concurrency int) *Executor {
	if concurrency <= 0 {
		concurrency = 32
	}
	return &Executor{
		client:      client,
		logger:      logger,
		concurrency: concurrency,
	}
}

type Result struct {
	Item  planner.Item
	Error error
}

func (e *Executor) Execute(ctx context.Context, items []planner.Item) []Result {
	results := make([]Result, len(items))

	sem := make(chan struct{}, e.concurrency)
	var wg sync.WaitGroup

	var deleteIndexes []int
	for i, item := range items {
		// Deletes are sent in batches below instead of one request per object.
		if item.Action == planner.ActionDelete {
			deleteIndexes = append(deleteIndexes, i)
			continue
		}

		wg.Add(1)
		go func(idx int, itm planner.Item) {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			if itm.Action == planner.ActionUpload {
				e.logger.Upload(itm.LocalPath, fmt.Sprintf("s3://%s/%s", itm.Bucket, itm.Key))
			}

			err := e.executeItem(ctx, itm)
			if err != nil {
				e.logger.Error("upload", fmt.Sprintf("%s/%s", itm.Bucket, itm.Key), err)
			}

			results[idx] = Result{
				Item:  itm,
				Error: err,
			}
		}(i, item)
	}

	for _, batch := range deleteBatches(items, deleteIndexes) {
		wg.Add(1)
		go func(batch []int) {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			e.deleteBatch(ctx, items, batch, results)
		}(batch)
	}

	wg.Wait()
	return results
}

func (e *Executor) executeItem(ctx context.Context, item planner.Item) error {
	switch item.Action {
	case planner.ActionUpload:
		return e.uploadFile(ctx, item)
	default:
		return nil
	}
}

// deleteBatches groups the indexes of delete items by bucket, keeping their order,
// and splits each group into batches of at most s3client.MaxDeleteObjectsKeys.
func deleteBatches(items []planner.Item, indexes []int) [][]int {
	var buckets []string
	byBucket := make(map[string][]int)
	for _, idx := range indexes {
		bucket := items[idx].Bucket
		if _, ok := byBucket[bucket]; !ok {
			buckets = append(buckets, bucket)
		}
		byBucket[bucket] = append(byBucket[bucket], idx)
	}

	var batches [][]int
	for _, bucket := range buckets {
		group := byBucket[bucket]
		for len(group) > 0 {
			n := min(len(group), s3client.MaxDeleteObjectsKeys)
			batches = append(batches, group[:n])
			group = group[n:]
		}
	}
	return batches
}

// deleteBatch deletes the items at the given indexes with one DeleteObjects request
// and records a result for each of them. All items in a batch share one bucket.
func (e *Executor) deleteBatch(ctx context.Context, items []planner.Item, batch []int, results []Result) {
	keys := make([]string, len(batch))
	for i, idx := range batch {
		itm := items[idx]
		keys[i] = itm.Key
		e.logger.Delete(fmt.Sprintf("s3://%s/%s", itm.Bucket, itm.Key))
	}

	resp, err := e.client.DeleteObjects(ctx, &s3client.DeleteObjectsRequest{
		Bucket: items[batch[0]].Bucket,
		Keys:   keys,
	})

	var keyErrors map[string]s3client.DeleteObjectError
	if err == nil && resp != nil {
		keyErrors = make(map[string]s3client.DeleteObjectError, len(resp.Errors))
		for _, keyErr := range resp.Errors {
			keyErrors[keyErr.Key] = keyErr
		}
	}

	for _, idx := range batch {
		itm := items[idx]

		var itemErr error
		if err != nil {
			itemErr = fmt.Errorf("failed to delete: %w", err)
		} else if keyErr, ok := keyErrors[itm.Key]; ok {
			itemErr = fmt.Errorf("failed to delete: %s: %s", keyErr.Code, keyErr.Message)
		}

		if itemErr != nil {
			e.logger.Error("delete", fmt.Sprintf("%s/%s", itm.Bucket, itm.Key), itemErr)
		}

		results[idx] = Result{
			Item:  itm,
			Error: itemErr,
		}
	}
}

func (e *Executor) uploadFile(ctx context.Context, item planner.Item) error {
	file, err := os.Open(item.LocalPath)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	contentType := item.Headers.ContentType
	if contentType == "" {
		contentType = guessContentType(item.LocalPath)
	}
	err = e.client.PutObject(ctx, &s3client.PutObjectRequest{
		Bucket:       item.Bucket,
		Key:          item.Key,
		Body:         file,
		Size:         item.Size,
		Checksum:     item.Checksum,
		ContentType:  contentType,
		CacheControl: item.Headers.CacheControl,
	})
	if err != nil {
		return fmt.Errorf("failed to upload: %w", err)
	}

	return nil
}

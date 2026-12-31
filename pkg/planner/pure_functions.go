package planner

import (
	"path"
	"path/filepath"
	"sort"

	"github.com/yuya-takeyama/strict-s3-sync/pkg/fnmatch"
)

func Phase1Compare(source []ItemMetadata, dest []ItemMetadata, deleteEnabled bool) Phase1Result {
	sourceMap := make(map[string]ItemMetadata)
	for _, item := range source {
		sourceMap[item.Path] = item
	}

	destMap := make(map[string]ItemMetadata)
	for _, item := range dest {
		destMap[item.Path] = item
	}

	result := Phase1Result{
		NewItems:     []ItemRef{},
		DeletedItems: []ItemRef{},
		SizeMismatch: []ItemRef{},
		NeedChecksum: []ItemRef{},
		Identical:    []ItemRef{},
	}

	for path, srcItem := range sourceMap {
		if destItem, exists := destMap[path]; exists {
			ref := ItemRef{Path: path, Size: srcItem.Size, Headers: srcItem.Headers}

			if srcItem.Size != destItem.Size {
				result.SizeMismatch = append(result.SizeMismatch, ref)
			} else if destItem.Checksum != "" && srcItem.Checksum != "" && srcItem.Checksum == destItem.Checksum {
				result.Identical = append(result.Identical, ref)
			} else {
				result.NeedChecksum = append(result.NeedChecksum, ref)
			}
		} else {
			result.NewItems = append(result.NewItems, ItemRef{
				Path:    path,
				Size:    srcItem.Size,
				Headers: srcItem.Headers,
			})
		}
	}

	if deleteEnabled {
		for path, destItem := range destMap {
			if _, exists := sourceMap[path]; !exists {
				result.DeletedItems = append(result.DeletedItems, ItemRef{
					Path: path,
					Size: destItem.Size,
				})
			}
		}
	}

	sortPhase1Result(&result)
	return result
}

func Phase3GeneratePlan(phase1 Phase1Result, checksums []ChecksumData, localBase string, bucket string, prefix string) []Item {
	items := []Item{}

	for _, ref := range phase1.NewItems {
		items = append(items, Item{
			Action:    ActionUpload,
			LocalPath: filepath.Join(localBase, ref.Path),
			Bucket:    bucket,
			Key:       path.Join(prefix, ref.Path),
			Size:      ref.Size,
			Reason:    "new file",
			Headers:   ref.Headers,
		})
	}

	for _, ref := range phase1.SizeMismatch {
		items = append(items, Item{
			Action:    ActionUpload,
			LocalPath: filepath.Join(localBase, ref.Path),
			Bucket:    bucket,
			Key:       path.Join(prefix, ref.Path),
			Size:      ref.Size,
			Reason:    "size differs",
			Headers:   ref.Headers,
		})
	}

	checksumMap := make(map[string]ChecksumData)
	for _, cs := range checksums {
		checksumMap[cs.ItemRef.Path] = cs
	}

	for _, ref := range phase1.NeedChecksum {
		if cs, exists := checksumMap[ref.Path]; exists {
			if cs.SourceChecksum != cs.DestChecksum {
				items = append(items, Item{
					Action:    ActionUpload,
					LocalPath: filepath.Join(localBase, ref.Path),
					Bucket:    bucket,
					Key:       path.Join(prefix, ref.Path),
					Size:      ref.Size,
					Reason:    "checksum differs",
					Headers:   ref.Headers,
				})
			} else if headersDiffer(ref.Headers, cs.DestHeaders) {
				items = append(items, Item{
					Action:    ActionUpload,
					LocalPath: filepath.Join(localBase, ref.Path),
					Bucket:    bucket,
					Key:       path.Join(prefix, ref.Path),
					Size:      ref.Size,
					Reason:    "headers differ",
					Headers:   ref.Headers,
				})
			} else {
				// Checksum and headers match, file is unchanged
				items = append(items, Item{
					Action:    ActionSkip,
					LocalPath: filepath.Join(localBase, ref.Path),
					Bucket:    bucket,
					Key:       path.Join(prefix, ref.Path),
					Size:      ref.Size,
					Reason:    "unchanged",
					Headers:   ref.Headers,
				})
			}
		}
	}

	for _, ref := range phase1.DeletedItems {
		items = append(items, Item{
			Action:    ActionDelete,
			LocalPath: "",
			Bucket:    bucket,
			Key:       path.Join(prefix, ref.Path),
			Size:      ref.Size,
			Reason:    "deleted locally",
		})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Action != items[j].Action {
			return items[i].Action < items[j].Action
		}
		return items[i].Key < items[j].Key
	})

	return items
}

// headersDiffer reports whether an object's stored headers differ from the specified
// ones. Headers that are not specified are ignored: S3 may have set its own default.
func headersDiffer(specified, stored ObjectHeaders) bool {
	return (specified.ContentType != "" && specified.ContentType != stored.ContentType) ||
		(specified.CacheControl != "" && specified.CacheControl != stored.CacheControl)
}

func sortPhase1Result(result *Phase1Result) {
	sortItemRefs := func(refs []ItemRef) {
		sort.Slice(refs, func(i, j int) bool {
			return refs[i].Path < refs[j].Path
		})
	}

	sortItemRefs(result.NewItems)
	sortItemRefs(result.DeletedItems)
	sortItemRefs(result.SizeMismatch)
	sortItemRefs(result.NeedChecksum)
	sortItemRefs(result.Identical)
}

func IsExcluded(path string, patterns []string) (bool, error) {
	for _, pattern := range patterns {
		matched, err := fnmatch.Match(pattern, path)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}

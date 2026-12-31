package planner

type ItemRef struct {
	Path string
	Size int64
	// Headers are the headers specified for the source file.
	Headers ObjectHeaders
}

type Phase1Result struct {
	NewItems     []ItemRef
	DeletedItems []ItemRef
	SizeMismatch []ItemRef
	NeedChecksum []ItemRef
	Identical    []ItemRef
}

type ChecksumData struct {
	ItemRef        ItemRef
	SourceChecksum string
	DestChecksum   string
	// DestHeaders are the headers stored with the S3 object.
	DestHeaders ObjectHeaders
}

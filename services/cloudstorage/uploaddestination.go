package cloudstorage

// ValidateUploadName applies the same segment rules as Files.Upload and
// Files.CreateFolder. Upload reservations validate the name before a durable
// destination is pinned, while the upload itself still goes through Files.
func ValidateUploadName(name string) error {
	return validateName(name)
}

// S3DestinationKey returns the exact object key for a new file below parent.
// Reservations sign and verify this key without re-deriving it in the handler.
func S3DestinationKey(parent Ref, name string) (string, error) {
	return s3Destination(parent, name)
}

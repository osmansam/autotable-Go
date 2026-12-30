package files

import (
	"io"
	"mime/multipart"

	"github.com/osmansam/autotableGo/utils"
)

type UploadService struct {
	store func(io.Reader) (string, error)
}

func NewUploadService() *UploadService {
	return &UploadService{store: utils.UploadToCloudinary}
}

// Upload streams the request's own file. It must not use a shared path: client
// filenames repeat, so simultaneous uploads would overwrite each other.
func (s *UploadService) Upload(header *multipart.FileHeader) (string, error) {
	file, err := header.Open()
	if err != nil {
		return "", err
	}
	defer file.Close()
	return s.store(file)
}

package files

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"sync"
	"testing"
)

func fileHeader(t *testing.T, name string, content []byte) *multipart.FileHeader {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("photo", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	_ = writer.Close()
	request := httptest.NewRequest("POST", "/", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	// The small limit makes large files spill to disk, as they do in the server.
	if err := request.ParseMultipartForm(1 << 10); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = request.MultipartForm.RemoveAll() })
	return request.MultipartForm.File["photo"][0]
}

func TestSimultaneousUploadsWithOneNameKeepTheirContents(t *testing.T) {
	const uploads = 20
	var arrived, finished sync.WaitGroup
	arrived.Add(uploads)
	service := &UploadService{store: func(reader io.Reader) (string, error) {
		// Read only after every upload has started, so any sharing shows.
		arrived.Done()
		arrived.Wait()
		content, err := io.ReadAll(reader)
		return string(content), err
	}}
	for i := range uploads {
		content := bytes.Repeat([]byte(fmt.Sprintf("customer-%02d|", i)), 1000*(i%2)+1)
		header := fileHeader(t, "photo.jpg", content)
		finished.Add(1)
		go func() {
			defer finished.Done()
			got, err := service.Upload(header)
			if err != nil || got != string(content) {
				t.Errorf("upload %d received other contents (error %v)", i, err)
			}
		}()
	}
	finished.Wait()
}

func TestUploadReturnsErrors(t *testing.T) {
	failure := errors.New("storage unavailable")
	service := &UploadService{store: func(io.Reader) (string, error) { return "", failure }}
	if _, err := service.Upload(fileHeader(t, "photo.jpg", []byte("content"))); !errors.Is(err, failure) {
		t.Fatalf("Upload() error = %v", err)
	}
	if _, err := service.Upload(&multipart.FileHeader{Filename: "missing.jpg"}); err == nil {
		t.Fatal("unreadable file accepted")
	}
}

func TestNewUploadServiceHasStorage(t *testing.T) {
	if NewUploadService().store == nil {
		t.Fatal("no storage configured")
	}
}

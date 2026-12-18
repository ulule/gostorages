package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/ulule/gostorages"
)

// recordingClient records the headers of the requests sent to S3.
type recordingClient struct {
	client  *http.Client
	mu      sync.Mutex
	headers []http.Header
}

func (c *recordingClient) Do(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.headers = append(c.headers, req.Header.Clone())
	c.mu.Unlock()
	return c.client.Do(req)
}

func TestFakeS3(t *testing.T) {
	backend := s3mem.New()
	if err := backend.CreateBucket("bucket"); err != nil {
		t.Fatal(err)
	}
	// over TLS, as the SDK only sends checksums with HTTPS
	server := httptest.NewTLSServer(gofakes3.New(backend).Server())
	defer server.Close()

	client := &recordingClient{client: server.Client()}
	storage, err := NewStorage(Config{
		AccessKeyID:      "key",
		SecretAccessKey:  "secret",
		Region:           "us-east-1",
		Bucket:           "bucket",
		Endpoint:         server.URL,
		UsePathStyle:     true,
		CustomHTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := storage.Stat(ctx, "missing.txt"); !errors.Is(err, gostorages.ErrNotExist) {
		t.Errorf("Stat: expected not exists, got %v", err)
	}
	if _, err := storage.Open(ctx, "missing.txt"); !errors.Is(err, gostorages.ErrNotExist) {
		t.Errorf("Open: expected not exists, got %v", err)
	}
	if _, _, err := storage.OpenWithStat(ctx, "missing.txt"); !errors.Is(err, gostorages.ErrNotExist) {
		t.Errorf("OpenWithStat: expected not exists, got %v", err)
	}

	for path, content := range map[string]string{
		"dir/hello.txt": "hello",
		// no extension and less than 512 bytes: the content type is sniffed
		"dir/noext": "<html><body>hi</body></html>",
	} {
		if err := storage.Save(ctx, bytes.NewBufferString(content), path); err != nil {
			t.Fatalf("Save %s: %v", path, err)
		}

		stat, err := storage.Stat(ctx, path)
		if err != nil {
			t.Fatalf("Stat %s: %v", path, err)
		}
		if stat.Size != int64(len(content)) {
			t.Errorf("Stat %s: expected size %d, got %d", path, len(content), stat.Size)
		}
		if stat.ModifiedTime.IsZero() {
			t.Errorf("Stat %s: expected a modification time", path)
		}

		r, stat, err := storage.OpenWithStat(ctx, path)
		if err != nil {
			t.Fatalf("OpenWithStat %s: %v", path, err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(data) != content {
			t.Errorf("OpenWithStat %s: expected %q, got %q (%v)", path, content, data, err)
		}
		if stat.Size != int64(len(content)) {
			t.Errorf("OpenWithStat %s: expected size %d, got %d", path, len(content), stat.Size)
		}
	}

	object, err := backend.HeadObject("bucket", "dir/noext")
	if err != nil {
		t.Fatal(err)
	}
	if contentType := object.Metadata["Content-Type"]; !strings.HasPrefix(contentType, "text/html") {
		t.Errorf("expected a sniffed text/html content type, got %q", contentType)
	}

	if err := storage.Delete(ctx, "dir/hello.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Stat(ctx, "dir/hello.txt"); !errors.Is(err, gostorages.ErrNotExist) {
		t.Errorf("Stat after Delete: expected not exists, got %v", err)
	}

	// S3 compatible services reject the checksums the SDK can send by default
	for _, header := range client.headers {
		for name := range header {
			name = strings.ToLower(name)
			if strings.HasPrefix(name, "x-amz-checksum-") || name == "x-amz-trailer" || name == "x-amz-sdk-checksum-algorithm" {
				t.Errorf("unexpected checksum header %s", name)
			}
		}
	}
}

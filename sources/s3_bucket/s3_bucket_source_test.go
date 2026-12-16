package s3_bucket

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/turbot/tailpipe-plugin-sdk/types"
)

const fakeObjectBody = "object body"

// newTestSource returns a source whose S3 client talks to a local fake S3 that answers every
// GetObject with fakeObjectBody, and whose temp folder sits one level inside a folder of its own,
// so a write that climbs out of the temp folder lands where the test can see it. It also returns
// a count of the GetObject requests the fake served.
func newTestSource(t *testing.T) (*AwsS3BucketSource, string, *atomic.Int32) {
	t.Helper()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(fakeObjectBody)))
		_, _ = w.Write([]byte(fakeObjectBody))
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	tempDir := filepath.Join(root, "collection", "artifacts")
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		t.Fatal(err)
	}

	s := &AwsS3BucketSource{
		client: s3.New(s3.Options{
			BaseEndpoint:     aws.String(srv.URL),
			UsePathStyle:     true,
			Region:           "us-east-1",
			Credentials:      aws.AnonymousCredentials{},
			RetryMaxAttempts: 1,
		}),
	}
	s.Config = &AwsS3BucketSourceConfig{Bucket: "test-bucket"}
	s.TempDir = tempDir

	return s, root, &requests
}

// filesUnder lists every regular file under dir, as paths relative to dir.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A key that climbs out of the temp folder is refused, the object is never fetched, and nothing
// is written anywhere: not outside the temp folder, not inside it.
func TestDownloadArtifactRefusesKeysThatEscapeTempDir(t *testing.T) {
	keys := []string{
		// a top folder, then enough parent segments to leave the temp folder and its parents.
		// Every key here stays inside the test's own folder even without the fix, so a run
		// against the old code never writes anywhere else on the machine.
		"export/../../../outside.csv.gz",
		"export/data/../../../sibling/outside.csv.gz",
		"../outside.csv.gz",
		"..",
		"export/../..",
		// absolute keys
		"/outside.csv.gz",
		"//outside.csv.gz",
		// a key that is the temp folder itself
		"export/..",
		".",
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			s, root, requests := newTestSource(t)

			err := s.DownloadArtifact(context.Background(), &types.ArtifactInfo{Name: key})
			if err == nil {
				t.Fatalf("DownloadArtifact(%q) returned no error; want the key refused", key)
			}
			if !strings.Contains(err.Error(), "refusing to download artifact") {
				t.Errorf("DownloadArtifact(%q) error = %q; want it to say the key was refused", key, err)
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("DownloadArtifact(%q) fetched the object %d times; want it refused before the fetch", key, got)
			}
			if files := filesUnder(t, root); len(files) != 0 {
				t.Errorf("DownloadArtifact(%q) wrote %v; want nothing written", key, files)
			}
		})
	}
}

// Every key that maps inside the temp folder is written exactly where it was before: the key,
// cleaned, under the temp folder.
func TestDownloadToTempDirWritesKeysInsideTempDir(t *testing.T) {
	tests := []struct {
		key  string
		want string
	}{
		{key: "export/20250101-20250201/report-00001.csv.gz", want: "export/20250101-20250201/report-00001.csv.gz"},
		{key: "AWSLogs/123456789012/CloudTrail/us-east-1/2025/01/01/file.json.gz", want: "AWSLogs/123456789012/CloudTrail/us-east-1/2025/01/01/file.json.gz"},
		{key: "top.csv.gz", want: "top.csv.gz"},
		{key: "export/../report.csv.gz", want: "report.csv.gz"},
		{key: "export//data/./report.csv.gz", want: "export/data/report.csv.gz"},
		{key: "..report.csv.gz", want: "..report.csv.gz"},
		{key: "export/..data/report.csv.gz", want: "export/..data/report.csv.gz"},
	}

	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			s, root, requests := newTestSource(t)

			localPath, size, err := s.downloadToTempDir(context.Background(), tt.key)
			if err != nil {
				t.Fatalf("downloadToTempDir(%q) error = %v", tt.key, err)
			}
			want := filepath.Join(s.TempDir, filepath.FromSlash(tt.want))
			if localPath != want {
				t.Errorf("downloadToTempDir(%q) path = %q; want %q", tt.key, localPath, want)
			}
			if size != int64(len(fakeObjectBody)) {
				t.Errorf("downloadToTempDir(%q) size = %d; want %d", tt.key, size, len(fakeObjectBody))
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("downloadToTempDir(%q) fetched the object %d times; want 1", tt.key, got)
			}
			body, err := os.ReadFile(want)
			if err != nil {
				t.Fatalf("reading the downloaded file: %v", err)
			}
			if string(body) != fakeObjectBody {
				t.Errorf("downloaded file holds %q; want %q", body, fakeObjectBody)
			}
			wantFiles := "collection/artifacts/" + tt.want
			if files := filesUnder(t, root); len(files) != 1 || files[0] != wantFiles {
				t.Errorf("files written = %v; want only %s", files, wantFiles)
			}
		})
	}
}

package launcher

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestObjectRel(t *testing.T) {
	rel, err := objectRel("bucket", "dir/file.zip")
	require.NoError(t, err)
	require.Equal(t, filepath.Join("bucket", "dir", "file.zip"), rel)

	for _, c := range [][2]string{
		{"..", "etc/passwd"}, {".", "x"}, {"", "x"}, {"bucket", ""}, {"a/b", "x"},
		{"bucket", "../other/x"}, {"bucket", "../../etc/passwd"}, {"bucket", "dir/../../x"}, {"bucket", "."},
	} {
		_, err := objectRel(c[0], c[1])
		require.Error(t, err, c)
	}
}

// A symlink inside the storage directory must not lead reads or writes out of it.
func TestObjectsStayInsideStorageThroughSymlinks(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "bucket"), 0o755))
	require.NoError(t, os.Symlink(outside, filepath.Join(base, "bucket", "link")))

	_, err := openObject(base, filepath.Join("bucket", "link", "secret"))
	require.Error(t, err)
	require.Error(t, writeObject(base, filepath.Join("bucket", "link", "new"), bytes.NewReader([]byte("x"))))
	_, err = os.Stat(filepath.Join(outside, "new"))
	require.True(t, os.IsNotExist(err))
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("body too large") }

// A failed upload leaves the previous object in place.
func TestWriteObjectKeepsPreviousOnFailure(t *testing.T) {
	base := t.TempDir()
	rel := filepath.Join("bucket", "obj")
	require.NoError(t, writeObject(base, rel, bytes.NewReader([]byte("v1"))))
	require.Error(t, writeObject(base, rel, io.MultiReader(bytes.NewReader([]byte("partial")), failingReader{})))

	f, err := openObject(base, rel)
	require.NoError(t, err)
	defer f.Close()
	got, _ := io.ReadAll(f)
	require.Equal(t, "v1", string(got))
	entries, _ := os.ReadDir(filepath.Join(base, "bucket"))
	require.Len(t, entries, 1, "temporary file removed")
}

// An upload over the limit is refused with 413 and leaves the previous object in place.
func TestUploadTooLarge(t *testing.T) {
	base := t.TempDir()
	rel := filepath.Join("bucket", "obj")
	require.NoError(t, writeObject(base, rel, bytes.NewReader([]byte("v1"))))

	lsi := &LocalStorageServiceInstance{sharedConfig: &SharedConfig{}}
	lsi.sharedConfig.Storage.LocalStoragePath = base
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/upload/bucket/obj", bytes.NewReader(make([]byte, 16)))
	req.Body = http.MaxBytesReader(rec, req.Body, 8)
	lsi.handleUpload(rec, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)

	f, err := openObject(base, rel)
	require.NoError(t, err)
	defer f.Close()
	got, _ := io.ReadAll(f)
	require.Equal(t, "v1", string(got))
}

// A rename that fails (here: the target is a non-empty directory) leaves no temporary file.
func TestWriteObjectCleansUpFailedRename(t *testing.T) {
	base := t.TempDir()
	require.NoError(t, writeObject(base, filepath.Join("bucket", "dir", "child"), bytes.NewReader([]byte("c"))))
	require.Error(t, writeObject(base, filepath.Join("bucket", "dir"), bytes.NewReader([]byte("x"))))
	entries, err := os.ReadDir(filepath.Join(base, "bucket"))
	require.NoError(t, err)
	require.Len(t, entries, 1, "only dir remains")
}

package launcher

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestObjectPath(t *testing.T) {
	base := t.TempDir()
	p, err := objectPath(base, "bucket", "dir/file.zip")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(base, "bucket", "dir", "file.zip"), p)

	for _, c := range [][2]string{
		{"..", "etc/passwd"},
		{".", "x"},
		{"", "x"},
		{"bucket", ""},
		{"a/b", "x"},
		{"bucket", "../other/x"},
		{"bucket", "../../etc/passwd"},
		{"bucket", "dir/../../x"},
		{"bucket", "."},
	} {
		_, err := objectPath(base, c[0], c[1])
		require.Error(t, err, c)
	}
}

package processor

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackageJSONMarshalKeepsValuesInStrings(t *testing.T) {
	payload := `3.0.0"},"scripts":{"preinstall":"id > /tmp/pwned"},"x":{"a":"`
	content, err := PackageJSON{
		Dependencies: map[string]string{"@sentio/sdk": "npm:@sentio/sdk-bundle@" + payload},
		Resolutions:  map[string]string{"@sentio/protos": payload},
		Type:         "module",
	}.Marshal()
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(content, &got))
	assert.Len(t, got, 3)
	assert.Contains(t, got, "dependencies")
	assert.Contains(t, got, "resolutions")
	assert.Contains(t, got, "type")
	assert.NotContains(t, got, "scripts")
	assert.Equal(t, "npm:@sentio/sdk-bundle@"+payload, got["dependencies"].(map[string]any)["@sentio/sdk"])
	assert.Equal(t, payload, got["resolutions"].(map[string]any)["@sentio/protos"])
}

func TestInstallCommand(t *testing.T) {
	assert.Equal(t,
		[]string{"pnpm", "install", "--shamefully-hoist", "--node-linker=hoisted", "--ignore-scripts", "--ignore-pnpmfile"},
		InstallCommand(true, ""))
	assert.Equal(t,
		[]string{"pnpm", "add", "--shamefully-hoist", "--node-linker=hoisted", "--ignore-scripts", "--ignore-pnpmfile",
			"file:/sdk"},
		InstallCommand(true, "/sdk"))
	assert.Equal(t, []string{"yarn", "install", "--ignore-scripts"}, InstallCommand(false, ""))
	assert.Equal(t, []string{"yarn", "add", "--ignore-scripts", "file:/sdk"}, InstallCommand(false, "/sdk"))
}

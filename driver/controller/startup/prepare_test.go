package startup

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sentioxyz/sentio-core/processor"
)

// legacyPackageJSON is the fmt.Sprintf template buildPackageJSON replaced,
// kept to show that valid versions produce the same package.json as before.
func legacyPackageJSON(t *testing.T, sdkVersion string, isAction bool) string {
	version, err := processor.ParseVersion(sdkVersion)
	require.NoError(t, err)
	runtimeVersion, err := processor.GetRuntimeVersion(sdkVersion)
	require.NoError(t, err)
	protosVersion := sdkVersion
	if version.IsDevelopmentVersion() {
		protosVersion = "^" + fmt.Sprint(version.Major) + ".0.0"
	}
	sdkPkg, sdkVer := processor.GetSDKPackageDep(sdkVersion)
	sdkDep := fmt.Sprintf(`"%s": "%s",`, sdkPkg, sdkVer)
	actionPkg := ""
	if isAction {
		actionPkg = fmt.Sprintf(`"@sentio/action": "%s",`, runtimeVersion)
	}
	return fmt.Sprintf(`{
	"dependencies": {
		%s
		%s
		"@sentio/runtime": "%s"
	},
	"resolutions": {
		"@sentio/protos": "%s",
		"@sentio/runtime": "%s"
	},
	"type": "module"
}
`, sdkDep, actionPkg, runtimeVersion, protosVersion, runtimeVersion)
}

func TestBuildPackageJSONMatchesLegacyTemplate(t *testing.T) {
	for _, sdkVersion := range []string{"4.6.2", "4.6.3-rc.1", "3.8.1", "3.8.1-rc3.1", "3.0.0-development"} {
		for _, isAction := range []bool{false, true} {
			name := fmt.Sprintf("%s action=%v", sdkVersion, isAction)
			version, err := processor.ParseSDKVersion(sdkVersion)
			require.NoError(t, err, name)
			got, err := buildPackageJSON(sdkVersion, version, "", false, isAction)
			require.NoError(t, err, name)
			assert.JSONEq(t, legacyPackageJSON(t, sdkVersion, isAction), string(got), name)
		}
	}
}

func TestBuildPackageJSONOverrides(t *testing.T) {
	version, err := processor.ParseSDKVersion("4.6.2")
	require.NoError(t, err)
	got, err := buildPackageJSON("4.6.2", version, "4.7.0", true, false)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"dependencies": {"@sentio/runtime": "4.7.0"},
		"resolutions": {"@sentio/protos": "4.6.2", "@sentio/runtime": "4.7.0"},
		"type": "module"
	}`, string(got))
}

// prepareEnv validates the sdk_version before it gets here, but the package.json
// must not let a value break out of its JSON string even if one slipped through.
func TestBuildPackageJSONEscapesInjectedVersion(t *testing.T) {
	payload := `4.6.2"},"scripts":{"preinstall":"id > /tmp/pwned"},"pnpm":{"configDependencies":{}},"x":{"a":"`
	_, err := processor.ParseSDKVersion(payload)
	require.Error(t, err, "prepareEnv refuses this version")

	version, err := processor.ParseVersion(payload) // the lenient parse used before the fix accepts it
	require.NoError(t, err)
	got, err := buildPackageJSON(payload, version, "", false, true)
	require.NoError(t, err)

	var pkg map[string]any
	require.NoError(t, json.Unmarshal(got, &pkg))
	assert.Len(t, pkg, 3, string(got))
	assert.NotContains(t, pkg, "scripts")
	assert.NotContains(t, pkg, "pnpm")
	assert.Equal(t, "npm:@sentio/sdk-bundle@"+payload, pkg["dependencies"].(map[string]any)["@sentio/sdk"])
	assert.Equal(t, payload, pkg["resolutions"].(map[string]any)["@sentio/protos"])

	// the template it replaced turns the same value into a lifecycle script
	var legacy map[string]any
	require.NoError(t, json.Unmarshal([]byte(legacyPackageJSON(t, payload, true)), &legacy))
	assert.Equal(t, map[string]any{"preinstall": "id > /tmp/pwned"}, legacy["scripts"])
}

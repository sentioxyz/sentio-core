package processor

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidateSDKVersion(t *testing.T) {
	for _, v := range []string{
		"4.6.2",
		"4.6.3-rc.1",
		"3.8.1-rc3.1",
		"2.63.1-rc2.1",
		"2.58.2-rc.39",
		"3.0.0-development",
		"1.36.3-rc.1",
		"0.0.13",
		"1.0.0+build.7",
		"1.0.0-alpha-1.beta+exp.sha.5114f85",
		"1.0.0-" + strings.Repeat("a", MaxSDKVersionLength-len("1.0.0-")),
	} {
		assert.NoError(t, ValidateSDKVersion(v), v)
		parsed, err := ParseSDKVersion(v)
		if assert.NoError(t, err, v) {
			assert.Equal(t, v, parsed.String())
		}
	}

	for _, v := range []string{
		"",
		// closes the JSON string it was once spliced into and adds a lifecycle script
		`3.0.0"},"scripts":{"preinstall":"id"},"x":{"a":"`,
		`4.6.2","pnpm":{"configDependencies":{}}`,
		"3.0.0 ",
		" 3.0.0",
		"3.0.0\n",
		"3.0.0\x00",
		"3.0",
		"3.0.0.1",
		"3.1.x",
		"v3.0.0",
		"^3.0.0",
		"~3.0.0",
		"03.0.0",
		"3.0.0-",
		"3.0.0-01",
		"3.0.0+",
		"3.0.0||4.0.0",
		"3.0.0-rc.1/../x",
		"latest",
		"npm:evil@1.0.0",
		"file:/etc",
		"3.0.0-a b",
		"3.0.0-é",
		"99999999999999999999.0.0",
		"1.0.0-" + strings.Repeat("a", MaxSDKVersionLength),
	} {
		assert.Error(t, ValidateSDKVersion(v), "%q", v)
		_, err := ParseSDKVersion(v)
		assert.Error(t, err, "%q", v)
	}
}

func TestVersionCheckInvalidClientVersion(t *testing.T) {
	// used to dereference a nil version (or exit) on a malformed client version
	assert.ErrorContains(t, VersionCheck(ServerMinVersion, "3.0"), "invalid sdk version")
	assert.ErrorContains(t, VersionCheck(ServerMinVersion, "abc"), "invalid sdk version")
	assert.NoError(t, VersionCheck(ServerMinVersion, "3.0.0-development"))
}

func TestVersionCheck(t *testing.T) {
	assert.ErrorContains(t, VersionCheck("1.0.0", "0.0.1"), "major")
	assert.NoError(t, VersionCheck("2.3.5", "2.3.0"))

	assert.ErrorContains(t, VersionCheck("1.2.0", "1.0.1"), "minor")
	assert.NoError(t, VersionCheck("1.2.0", "1.3.1"))
	assert.NoError(t, VersionCheck("1.3.5", "1.3.4"))

	assert.NoError(t, VersionCheck("1.2.5", "1.2.10"))
	assert.NoError(t, VersionCheck("1.2.5", "1.2.4"))
	assert.NoError(t, VersionCheck("1.2.5", "1.2.5"))

	assert.NoError(t, VersionCheck("1.2.5", "1.3.0-rc"))
}

func TestVersionParse(t *testing.T) {
	v, _ := ParseVersion("1.0.0")
	assert.True(t, v.Major == 1 && v.Minor == 0 && v.Patch == "0")

	v, _ = ParseVersion("1.0.1-rc.1")
	assert.True(t, v.Major == 1 && v.Minor == 0 && v.Patch == "1-rc.1")

	runtime, _ := GetRuntimeVersion("2.1.0")
	assert.Equal(t, "^2.0.0", runtime)

	runtime, _ = GetRuntimeVersion("2.2.0-rc")
	assert.Equal(t, "^2.0.0", runtime)

	runtime, _ = GetRuntimeVersion("1.1.0")
	assert.Equal(t, "^1.0.0", runtime)

}

func TestGetSDKPackageDep(t *testing.T) {
	var pkg, ver string

	pkg, ver = GetSDKPackageDep("2.1.0")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "2.1.0", ver)

	pkg, ver = GetSDKPackageDep("1.38.0")
	assert.Equal(t, "@sentio/sdk-all", pkg)
	assert.Equal(t, "1.38.0", ver)

	pkg, ver = GetSDKPackageDep("1.32.0")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "1.32.0", ver)

	pkg, ver = GetSDKPackageDep("2.40.0")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "2.40.0", ver)

	pkg, ver = GetSDKPackageDep("2.41.0")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "2.41.0", ver)

	pkg, ver = GetSDKPackageDep("2.40.0-rc.44")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "2.40.0-rc.44", ver)

	pkg, ver = GetSDKPackageDep("2.48.0-rc.1")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "npm:@sentio/sdk-bundle@2.48.0-rc.1", ver)

	pkg, ver = GetSDKPackageDep("2.48.0")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "npm:@sentio/sdk-bundle@2.48.0", ver)

	pkg, ver = GetSDKPackageDep("2.58.2-rc.39")
	assert.Equal(t, "@sentio/sdk", pkg)
	assert.Equal(t, "npm:@sentio/sdk-bundle@2.58.2-rc.39", ver)
}

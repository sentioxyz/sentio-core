package processor

import (
	"encoding/json"
)

// PackageJSON is the package.json the driver writes into a processor's
// environment before installing it. It carries only the fields the driver sets.
// Always serialize it with Marshal, never by formatting strings: the versions in
// it derive from the client-supplied sdk_version, and a string spliced into
// hand-written JSON can add fields such as "scripts" or "pnpm" that make the
// package manager run code as the prepare container's user.
type PackageJSON struct {
	Dependencies map[string]string `json:"dependencies"`
	Resolutions  map[string]string `json:"resolutions"`
	Type         string            `json:"type"`
}

// Marshal encodes the package.json with encoding/json.
func (p PackageJSON) Marshal() ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// InstallCommand returns the command line (program first) that installs the
// dependencies of a prepared processor environment, or adds localSDK to it when
// it is non-empty (development only).
//
// Lifecycle scripts are ignored: the processor-runner only needs the packages
// unpacked, and pnpm 10 already skips the scripts of dependencies by default, so
// this only stops scripts that the root package.json itself declares. pnpmfiles
// are ignored too, because pnpm loads a pnpmfile from a config dependency
// (pnpm.configDependencies) even when scripts are ignored.
func InstallCommand(usePNPM bool, localSDK string) []string {
	if usePNPM {
		args := []string{"pnpm"}
		if localSDK != "" {
			args = append(args, "add")
		} else {
			args = append(args, "install")
		}
		args = append(args, "--shamefully-hoist", "--node-linker=hoisted", "--ignore-scripts", "--ignore-pnpmfile")
		if localSDK != "" {
			args = append(args, "file:"+localSDK)
		}
		return args
	}
	if localSDK != "" {
		return []string{"yarn", "add", "--ignore-scripts", "file:" + localSDK}
	}
	return []string{"yarn", "install", "--ignore-scripts"}
}

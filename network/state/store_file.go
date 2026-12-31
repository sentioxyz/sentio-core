package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// FileStore keeps the state in one YAML file. Save replaces the file as a
// whole: a reader, or a process that starts after the writer was killed,
// finds one saved state or the next.
type FileStore struct {
	filename string
}

func NewFileStore(filename string) *FileStore {
	return &FileStore{filename: filename}
}

// Load reads the state; a missing file is an empty state. It also removes
// what an interrupted Save left next to the file, so it is called before the
// first Save and not while another FileStore writes the same file.
func (s *FileStore) Load(ctx context.Context) (*PlainState, error) {
	removeTempFiles(s.filename)
	state := PlainState{
		ProcessorAllocations: map[string]map[uint64]ProcessorAllocation{},
		ProcessorInfos:       map[string]ProcessorInfo{},
		IndexerInfos:         map[uint64]IndexerInfo{},
		HostedProcessors:     map[string]bool{},
		Databases:            map[string]DatabaseInfo{},
		TableSchemas:         map[string]TableSchemaInfo{},
		DatabasePermissions:  map[string]map[string]string{},
		Operators:            map[string]map[string]bool{},
	}
	data, err := os.ReadFile(s.filename)
	if err != nil {
		if os.IsNotExist(err) {
			return &state, nil
		}
		return nil, err
	}
	if err := checkComplete(data); err != nil {
		return nil, fmt.Errorf("state file %s: %w", s.filename, err)
	}
	err = yaml.Unmarshal(data, &state)
	if err != nil {
		return nil, err
	}
	if state.ProcessorAllocations == nil {
		state.ProcessorAllocations = map[string]map[uint64]ProcessorAllocation{}
	}
	if state.ProcessorInfos == nil {
		state.ProcessorInfos = map[string]ProcessorInfo{}
	}
	if state.IndexerInfos == nil {
		state.IndexerInfos = map[uint64]IndexerInfo{}
	}
	if state.HostedProcessors == nil {
		state.HostedProcessors = map[string]bool{}
	}
	if state.Databases == nil {
		state.Databases = map[string]DatabaseInfo{}
	}
	if state.TableSchemas == nil {
		state.TableSchemas = map[string]TableSchemaInfo{}
	}
	if state.DatabasePermissions == nil {
		state.DatabasePermissions = map[string]map[string]string{}
	}
	if state.Operators == nil {
		state.Operators = map[string]map[string]bool{}
	}
	return &state, nil
}

// keysOfEveryFile are the keys that Load requires. Every Save since
// table_schemas was added writes them. A key that came later is not one of
// them: a file without it still loads.
var keysOfEveryFile = []string{
	"last_block", "processor_allocations", "processor_infos", "indexer_infos", "hosted_processors",
	"databases", "table_schemas", "database_permissions", "operators",
}

// checkComplete returns an error if data is not a whole state file. A file
// that was cut off can still be YAML, so the keys and the end of the last line
// are checked.
func checkComplete(data []byte) error {
	var content map[string]yaml.Node
	if err := yaml.Unmarshal(data, &content); err != nil {
		return err
	}
	for _, key := range keysOfEveryFile {
		if _, ok := content[key]; !ok {
			return fmt.Errorf("the file is not complete, it has no %s: remove it to build the state from the start", key)
		}
	}
	if !bytes.HasSuffix(data, []byte("\n")) {
		return errors.New("the file is not complete, its last line has no end: remove it to build the state from the start")
	}
	return nil
}

func (s *FileStore) Save(ctx context.Context, state State) error {
	plainState := &PlainState{
		LastBlock:            state.GetLastBlock(),
		LastBlockHash:        LastBlockHash(state),
		Mirror:               MirrorStatusOf(state),
		ProcessorAllocations: state.GetProcessorAllocations(),
		ProcessorInfos:       state.GetProcessorInfos(),
		IndexerInfos:         state.GetIndexerInfos(),
		HostedProcessors:     state.GetHostedProcessors(),
		Databases:            state.GetDatabases(),
		TableSchemas:         state.GetTableSchemas(),
		DatabasePermissions:  state.GetDatabasePermissions(),
		Operators:            state.GetOperators(),
	}
	data, err := encodeState(plainState)
	if err != nil {
		return err
	}
	return replaceFile(s.filename, data, 0644)
}

func (s *FileStore) Close() error {
	return nil
}

// tempPrefix starts the names of the files that replaceFile writes next to
// path before they take its place.
func tempPrefix(path string) string { return "." + filepath.Base(path) + ".tmp-" }

// resolveLink returns the file that path stands for: a symbolic link is
// followed, also to a file that does not exist yet, and not replaced.
func resolveLink(path string) string {
	for range 40 { // about as many as the kernel follows
		target, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Dir(path) + string(filepath.Separator) + target
		}
		path = target
	}
	return path
}

// replaceFile gives the file at path new content in one step. The content
// is on disk before it takes the place of the old one, and so is the change
// of the directory when replaceFile returns. If it fails before that step,
// the file is as it was. An existing file keeps its permissions, a new one
// gets perm without what the umask takes away, as from os.WriteFile.
func replaceFile(path string, data []byte, perm fs.FileMode) (err error) {
	path = resolveLink(path)
	old, statErr := os.Stat(path)
	if statErr == nil {
		perm = 0o600 // until it gets those of the old file
	}
	dir := filepath.Dir(path)
	name := filepath.Join(dir, tempPrefix(path)+strconv.FormatUint(rand.Uint64(), 36))
	temp, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = temp.Close()
			_ = os.Remove(temp.Name())
		}
	}()
	if statErr == nil {
		if err := temp.Chmod(old.Mode().Perm()); err != nil {
			return err
		}
	}
	if _, err := temp.Write(data); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	// Some file systems do not sync directories and say so.
	if err := d.Sync(); err != nil && !errors.Is(err, errors.ErrUnsupported) && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	return nil
}

// removeTempFiles clears what an interrupted replaceFile left. Nothing reads
// these files, so one that cannot be removed does no harm.
func removeTempFiles(path string) {
	path = resolveLink(path)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), tempPrefix(path)) {
			_ = os.Remove(filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}
}

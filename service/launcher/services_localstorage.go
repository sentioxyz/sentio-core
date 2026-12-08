package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"

	"sentioxyz/sentio-core/common/log"
)

// LocalStorageService implements the Service interface for local storage HTTP endpoints
type LocalStorageService struct{}

// NewLocalStorageService creates a new local storage service factory
func NewLocalStorageService() Service {
	return &LocalStorageService{}
}

// Create creates a new local storage service instance
func (ls *LocalStorageService) Create(name string, serviceConfig *ServiceConfig, sharedConfig *SharedConfig) (ServiceInstance, error) {
	return &LocalStorageServiceInstance{
		name:          name,
		serviceConfig: serviceConfig,
		sharedConfig:  sharedConfig,
		status:        StatusStopped,
	}, nil
}

// LocalStorageServiceInstance represents a running local storage service instance
type LocalStorageServiceInstance struct {
	name          string
	serviceConfig *ServiceConfig
	sharedConfig  *SharedConfig
	status        ServiceStatus
	mutex         sync.RWMutex
}

// Initialize initializes the local storage service
func (lsi *LocalStorageServiceInstance) Initialize(ctx context.Context) error {
	lsi.mutex.Lock()
	defer lsi.mutex.Unlock()

	if lsi.status == StatusRunning {
		return fmt.Errorf("service %s is already initialized", lsi.name)
	}

	lsi.status = StatusStarting
	log.Infof("Initializing local storage service %s", lsi.name)

	// Get storage path from shared config
	localStoragePath := lsi.sharedConfig.Storage.LocalStoragePath
	if localStoragePath == "" {
		return fmt.Errorf("local_storage_path is required for localstorage service")
	}

	// Create directory if it doesn't exist
	if err := os.MkdirAll(localStoragePath, 0755); err != nil {
		return fmt.Errorf("failed to create local storage directory %s: %v", localStoragePath, err)
	}

	lsi.status = StatusStopped
	log.Infof("%s initialized with path: %s", lsi.name, localStoragePath)

	return nil
}

// Register registers the local storage HTTP endpoints on the HTTP mux
func (lsi *LocalStorageServiceInstance) Register(grpcServer *grpc.Server, mux *runtime.ServeMux, httpPort int) error {
	lsi.mutex.Lock()
	defer lsi.mutex.Unlock()

	// Register upload handler using HandlePath
	// The grpc-gateway mux needs a pattern-based registration
	// Support both POST and PUT for upload
	err := mux.HandlePath("POST", "/upload/**", func(w http.ResponseWriter, r *http.Request, pathParams map[string]string) {
		lsi.handleUpload(w, r)
	})
	if err != nil {
		return fmt.Errorf("failed to register upload POST handler: %v", err)
	}
	err = mux.HandlePath("PUT", "/upload/**", func(w http.ResponseWriter, r *http.Request, pathParams map[string]string) {
		lsi.handleUpload(w, r)
	})
	if err != nil {
		return fmt.Errorf("failed to register upload PUT handler: %v", err)
	}

	// Register download handler
	err = mux.HandlePath("GET", "/download/**", func(w http.ResponseWriter, r *http.Request, pathParams map[string]string) {
		lsi.handleDownload(w, r)
	})
	if err != nil {
		return fmt.Errorf("failed to register download handler: %v", err)
	}

	log.Infof("Local storage service %s registered HTTP endpoints on port %d", lsi.name, httpPort)
	return nil
}

// Start starts any background processes (none needed for local storage)
func (lsi *LocalStorageServiceInstance) Start(ctx context.Context) error {
	lsi.mutex.Lock()
	defer lsi.mutex.Unlock()

	if lsi.status == StatusRunning {
		return fmt.Errorf("service %s is already running", lsi.name)
	}

	lsi.status = StatusRunning
	log.Infof("%s started", lsi.name)

	return nil
}

// Stop stops the local storage service
func (lsi *LocalStorageServiceInstance) Stop(ctx context.Context) error {
	lsi.mutex.Lock()
	defer lsi.mutex.Unlock()

	if lsi.status == StatusStopped {
		return nil
	}

	lsi.status = StatusStopping
	log.Infof("Stopping service %s", lsi.name)

	lsi.status = StatusStopped
	log.Infof("%s stopped", lsi.name)

	return nil
}

// Status returns the current status of the service
func (lsi *LocalStorageServiceInstance) Status() string {
	lsi.mutex.RLock()
	defer lsi.mutex.RUnlock()
	return string(lsi.status)
}

// Name returns the name of the service instance
func (lsi *LocalStorageServiceInstance) Name() string {
	return lsi.name
}

// Type returns the type of the service
func (lsi *LocalStorageServiceInstance) Type() string {
	return "localstorage"
}

// maxUploadBytes bounds a single uploaded object.
const maxUploadBytes = 1 << 30

// objectRel turns {bucket}/{object} from a request path into a path relative to the storage
// directory, refusing anything that would leave its bucket (".." segments, absolute paths).
// Opening the result through an os.Root also stops symlinks inside the storage directory
// from leading out of it.
func objectRel(bucket, object string) (string, error) {
	if bucket == "" || object == "" || bucket == "." || bucket == ".." || strings.ContainsAny(bucket, `/\\`) {
		return "", fmt.Errorf("invalid bucket %q", bucket)
	}
	rel := filepath.Join(bucket, object)
	inBucket, err := filepath.Rel(bucket, rel)
	if err != nil || inBucket == "." || inBucket == ".." || strings.HasPrefix(inBucket, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid object %q", object)
	}
	return rel, nil
}

// writeObject stores r at rel under basePath. It writes a temporary file and renames it into
// place, so a failed or oversized upload leaves any previous object untouched.
func writeObject(basePath, rel string, r io.Reader) error {
	if err := os.MkdirAll(basePath, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(rel), 0755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.upload-%d", rel, time.Now().UnixNano())
	f, err := root.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, rel); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// openObject opens rel under basePath without following links out of it.
func openObject(basePath, rel string) (*os.File, error) {
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}

// handleUpload handles file upload requests
func (lsi *LocalStorageServiceInstance) handleUpload(w http.ResponseWriter, r *http.Request) {
	// Parse URL path: /upload/{bucket}/{object}
	path := strings.TrimPrefix(r.URL.Path, "/upload/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 2 {
		http.Error(w, "Invalid upload path, expected /upload/{bucket}/{object}", http.StatusBadRequest)
		return
	}
	bucket := parts[0]
	object := parts[1]

	log.Infof("Upload request: bucket=%s, object=%s, method=%s, content-length=%d", bucket, object, r.Method, r.ContentLength)

	// Support both PUT (S3-style) and POST (Multipart)
	var fileReader io.Reader

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if r.Method == http.MethodPut {
		// S3-compatible upload: Body is the file content
		fileReader = r.Body
		defer r.Body.Close()
	} else {
		// Legacy Multipart upload
		// Parse multipart form
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			http.Error(w, fmt.Sprintf("Failed to parse multipart form: %v", err), http.StatusBadRequest)
			return
		}

		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to get file from form: %v", err), http.StatusBadRequest)
			return
		}
		defer file.Close()
		fileReader = file
	}

	rel, err := objectRel(bucket, object)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := writeObject(lsi.sharedConfig.Storage.LocalStoragePath, rel, fileReader); err != nil {
		code := http.StatusInternalServerError
		if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, fmt.Sprintf("Failed to write file: %v", err), code)
		return
	}

	log.Infof("Successfully uploaded file: %s/%s", bucket, object)
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "File uploaded successfully: %s/%s\n", bucket, object)
}

// handleDownload handles file download requests
func (lsi *LocalStorageServiceInstance) handleDownload(w http.ResponseWriter, r *http.Request) {
	// Parse URL path: /download/{bucket}/{object}
	path := strings.TrimPrefix(r.URL.Path, "/download/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 2 {
		http.Error(w, "Invalid download path, expected /download/{bucket}/{object}", http.StatusBadRequest)
		return
	}
	bucket := parts[0]
	object := parts[1]

	log.Infof("Download request: bucket=%s, object=%s", bucket, object)

	rel, err := objectRel(bucket, object)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Open file
	file, err := openObject(lsi.sharedConfig.Storage.LocalStoragePath, rel)
	if err != nil {
		if os.IsNotExist(err) {
			http.Error(w, "File not found", http.StatusNotFound)
		} else {
			http.Error(w, fmt.Sprintf("Failed to open file: %v", err), http.StatusInternalServerError)
		}
		return
	}
	defer file.Close()

	// Get file info for ServeContent
	fileInfo, err := file.Stat()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to stat file: %v", err), http.StatusInternalServerError)
		return
	}

	// Set Content-Disposition header for download
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filepath.Base(object)))
	http.ServeContent(w, r, filepath.Base(object), fileInfo.ModTime(), file)

	log.Infof("Successfully served file: %s/%s", bucket, object)
}

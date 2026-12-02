package processor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"sentioxyz/sentio-core/service/processor/protos"
)

// A value that closes the JSON string of the package.json the driver used to
// build with fmt.Sprintf, and adds a lifecycle script.
const injectedSDKVersion = `3.0.0"},"scripts":{"preinstall":"id"},"x":{"a":"`

func TestCheckSDKVersion(t *testing.T) {
	assert.NoError(t, CheckSDKVersion(""))
	assert.NoError(t, CheckSDKVersion("4.6.2"))
	assert.NoError(t, CheckSDKVersion("4.6.3-rc.1"))
	assert.NoError(t, CheckSDKVersion("3.0.0-development"))
	for _, v := range []string{injectedSDKVersion, "3.0", "latest", "npm:evil@1.0.0"} {
		assert.Equal(t, codes.InvalidArgument, status.Code(CheckSDKVersion(v)), v)
	}
}

// Every RPC that stores a client-supplied sdk_version rejects an invalid one
// before it looks anything up; the zero Service would panic on any lookup.
func TestUploadRPCsRejectInvalidSDKVersion(t *testing.T) {
	ctx := context.Background()
	s := &Service{}
	calls := map[string]func() error{
		"InitUpload": func() error {
			_, err := s.InitUpload(ctx, &protos.InitUploadRequest{ProjectSlug: "o/p", SdkVersion: injectedSDKVersion})
			return err
		},
		"FinishUpload": func() error {
			_, err := s.FinishUpload(ctx, &protos.FinishUploadRequest{ProjectSlug: "o/p", SdkVersion: injectedSDKVersion})
			return err
		},
		"InitBatchUpload": func() error {
			_, err := s.InitBatchUpload(ctx, &protos.InitBatchUploadRequest{
				ProjectOwner: "o", ProjectSlug: "p", SdkVersion: injectedSDKVersion})
			return err
		},
		"FinishBatchUpload": func() error {
			_, err := s.FinishBatchUpload(ctx, &protos.FinishBatchUploadRequest{
				ProjectOwner: "o", ProjectSlug: "p", SdkVersion: injectedSDKVersion})
			return err
		},
		"RunProcessor": func() error {
			_, err := s.RunProcessor(ctx, &protos.RunProcessorRequest{ProjectId: "p", SdkVersion: injectedSDKVersion})
			return err
		},
	}
	for name, call := range calls {
		var err error
		assert.NotPanics(t, func() { err = call() }, name)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
	}
}

package startup

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Only the node's usage and database registry channels share this identity.
// A dedicated per-node CA isolates them from the general service PKI.
func (c *baseStartupController) usageDialOptions() ([]grpc.DialOption, error) {
	dir := os.Getenv("SENTIO_USAGE_CLIENT_TLS_DIR")
	if dir == "" {
		return c.dialOptions(), nil
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"))
	if err != nil {
		return nil, fmt.Errorf("load usage client identity: %w", err)
	}
	pem, err := os.ReadFile(filepath.Join(dir, "server-ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("load usage server CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("invalid usage server CA")
	}
	// Override the generic RPC package's fixed 0.0.0.0 authority.
	return append(c.dialOptions(), grpc.WithAuthority("127.0.0.1"), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert},
	}))), nil
}

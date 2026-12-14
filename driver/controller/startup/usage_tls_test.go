package startup

import "testing"

func TestUsageTLSOptIn(t *testing.T) {
	c := &baseStartupController{}
	t.Setenv("SENTIO_USAGE_CLIENT_TLS_DIR", "")
	if opts, err := c.usageDialOptions(); err != nil || len(opts) != len(c.dialOptions()) {
		t.Fatal("default driver options changed")
	}
	t.Setenv("SENTIO_USAGE_CLIENT_TLS_DIR", t.TempDir())
	if opts, err := c.usageDialOptions(); err == nil || opts != nil {
		t.Fatal("incomplete identity must fail closed")
	}
}

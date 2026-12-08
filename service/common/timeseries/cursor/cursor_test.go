package cursor

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsKey(t *testing.T) {
	assert.True(t, IsKey(NewCursor(nil, nil).Cursor()))
	assert.True(t, IsKey(NewInfiniteCursorWithStep(10).Cursor()))

	assert.False(t, IsKey(""))
	assert.False(t, IsKey(cursorKeyPrefix))
	assert.False(t, IsKey("some-other-redis-key"))
	assert.False(t, IsKey(cursorKeyPrefix+"short"))
	key := NewCursor(nil, nil).Cursor()
	assert.False(t, IsKey("x"+key[1:]+"x"))
}

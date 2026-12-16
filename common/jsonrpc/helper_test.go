package jsonrpc

import (
	"context"
	"fmt"
	"github.com/stretchr/testify/assert"
	"strconv"
	"testing"
)

func Test_CallMethod(t *testing.T) {
	type Book struct {
		Name   string `json:"name"`
		Author string `json:"author"`
	}
	f0 := func(ctx context.Context, arg0 int) (int, error) {
		return arg0 + 1, nil
	}
	f1 := func(ctx context.Context, book Book) (Book, error) {
		return Book{
			Name:   book.Name + "_xxx",
			Author: book.Author,
		}, nil
	}
	f2 := func(ctx context.Context, book Book, num int64) (Book, error) {
		return Book{
			Name:   book.Name + "_" + strconv.FormatInt(num, 10),
			Author: book.Author,
		}, nil
	}

	r, err := CallMethod(f0, context.Background(), []byte("123"))
	assert.NoError(t, err)
	assert.Equal(t, 124, r)

	r, err = CallMethod(f0, context.Background(), []byte("[123]"))
	assert.NoError(t, err)
	assert.Equal(t, 124, r)

	r, err = CallMethod(f1, context.Background(), []byte(`{"name":"foo","author":"bar"}`))
	assert.NoError(t, err)
	assert.Equal(t, Book{
		Name:   "foo_xxx",
		Author: "bar",
	}, r)

	r, err = CallMethod(f2, context.Background(), []byte(`[{"name":"foo","author":"bar"},123]`))
	assert.NoError(t, err)
	assert.Equal(t, Book{
		Name:   "foo_123",
		Author: "bar",
	}, r)

	r, err = CallMethod(f2, context.Background(), []byte(`[{"name":"foo","author":"bar"}]`))
	assert.NoError(t, err)
	assert.Equal(t, Book{
		Name:   "foo_0",
		Author: "bar",
	}, r)

	r, err = CallMethod(f2, context.Background(), []byte(`[{"name":"foo","author":"bar"},456,789]`))
	assert.Equal(t, err.Error(), "too many arguments, want at most 2")
	assert.Nil(t, r)
}

type testObj struct {
	p int
}

func (o *testObj) foo1(ctx context.Context, arg0 int) (int, error) {
	return arg0 + o.p, nil
}

func (o *testObj) foo2(ctx context.Context, arg0 string, arg1 int) (string, error) {
	return fmt.Sprintf("%s_%d", arg0, arg1+o.p), nil
}

func Test_CallMethod2(t *testing.T) {
	obj := testObj{234}

	r, err := CallMethod(obj.foo1, context.Background(), []byte("123"))
	assert.NoError(t, err)
	assert.Equal(t, 357, r)

	r, err = CallMethod(obj.foo1, context.Background(), []byte("[123]"))
	assert.NoError(t, err)
	assert.Equal(t, 357, r)

	r, err = CallMethod(obj.foo2, context.Background(), []byte(`["abc",123]`))
	assert.NoError(t, err)
	assert.Equal(t, "abc_357", r)
}

func Test_getCtxData(t *testing.T) {
	ctx0 := context.Background()
	d := &CtxData{
		ReqID:    1,
		ReqSubID: 2,
	}
	ctx1 := setCtxData(ctx0, d)
	assert.Equal(t, &CtxData{
		ReqID:    1,
		ReqSubID: 2,
	}, GetCtxData(ctx1))

	ctx2 := context.WithValue(ctx1, struct{}{}, nil)
	assert.Equal(t, &CtxData{
		ReqID:    1,
		ReqSubID: 2,
	}, GetCtxData(ctx2))
}

func TestRequestSourceUintLabel(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  uint64
		ok    bool
	}{
		{float64(100), 100, true}, // the form a label from RequestSourceHeader takes
		{float64(0), 0, true},
		{int(7), 7, true},
		{int64(7), 7, true},
		{uint64(7), 7, true},
		{float64(-1), 0, false},
		{1.5, 0, false},
		{int(-1), 0, false},
		{"100", 0, false},
		{true, 0, false},
		{nil, 0, false},
	} {
		got, ok := RequestSource{Labels: map[string]any{"k": tc.value}}.UintLabel("k")
		assert.Equal(t, tc.ok, ok, "%v", tc.value)
		assert.Equal(t, tc.want, got, "%v", tc.value)
	}
	_, ok := RequestSource{}.UintLabel("k")
	assert.False(t, ok)
}

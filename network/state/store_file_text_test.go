package state

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// fillAll sets everything in v: each string to the next text, each number to
// another number, and it gives each map and slice up to n entries. It works
// on the type, so a field that PlainState gets later is covered as well.
func fillAll(v reflect.Value, n int, text func() string, number *uint64) {
	*number++
	switch v.Kind() {
	case reflect.String:
		v.SetString(text())
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(*number % 200)
	case reflect.Int32:
		v.SetInt(int64(*number % 200))
	case reflect.Struct:
		for i := range v.NumField() {
			fillAll(v.Field(i), n, text, number)
		}
	case reflect.Slice:
		if n > 0 {
			v.Set(reflect.MakeSlice(v.Type(), n, n))
		}
		for i := range n {
			fillAll(v.Index(i), n, text, number)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		for range n {
			key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
			fillAll(key, n, text, number)
			fillAll(elem, n, text, number)
			v.SetMapIndex(key, elem)
		}
	default:
		panic(fmt.Sprintf("a state has a %s: extend fillAll", v.Type()))
	}
}

func filledState(n int, text func() string) *PlainState {
	var st PlainState
	var number uint64
	fillAll(reflect.ValueOf(&st).Elem(), n, text, &number)
	return &st
}

// requireSurvives saves st and loads it, and does the same with what it got.
// The state is the same both times, and so is the file.
func requireSurvives(t *testing.T, path string, st *PlainState) {
	t.Helper()
	ctx, store, state := context.Background(), NewFileStore(path), st
	var files [2]string
	for i := range files {
		require.NoError(t, store.Save(ctx, state))
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		files[i] = string(data)
		state, err = store.Load(ctx)
		require.NoError(t, err, "%s", data)
		require.Equal(t, st, state, "%s", data)
	}
	if strings.Contains(files[0], "? !!binary") {
		// yaml.v3 compares keys as runes, so two that differ only in bytes
		// that are not UTF-8 have no order.
		for i := range files {
			lines := strings.Split(files[i], "\n")
			slices.Sort(lines)
			files[i] = strings.Join(lines, "\n")
		}
	}
	require.Equal(t, files[0], files[1])
}

// Each of these is in every place of a state that takes a text: as a value,
// as the key of a map and in the entries of a list.
func TestFileStoreKeepsUnusualTexts(t *testing.T) {
	for _, text := range []string{
		"\t\n", "\ta\n", "\t\na", "\ta\nb", "\t\n\n",
		"\n", "\na", "\n\n", "\n:", "\n-", "\n?", "\n#", "\n a", "\n\ta",
		" \na", " a\nb", "  a\n b", "\n  type A {\n    id: ID!\n  }\n",
		"\u2028", "\u2028a", "\u2028\n", "\n\u2028", "\u2029a\nb",
		"<<",
	} {
		t.Run(fmt.Sprintf("%q", text), func(t *testing.T) {
			requireSurvives(t, filepath.Join(t.TempDir(), "state.yaml"), filledState(1, func() string { return text }))
		})
	}
}

// The decoder takes two keys for the same if they are written alike, also
// if one of them is the base64 of the other.
func TestFileStoreKeepsKeysApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.yaml")
	for _, keys := range [][]string{
		{"\xff", "/w==", "/w==\n"},
		{"/w==\n", "L3c9PQo=", "L3c9PQo=\n"},
	} {
		st := filledState(0, func() string { return "" })
		for _, key := range keys {
			st.ProcessorInfos[key] = ProcessorInfo{ProcessorId: key}
		}
		requireSurvives(t, path, st)
	}
}

func TestFileStoreKeepsEveryText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.yaml")
	valid := []string{
		"\t", "\n", "\r", " ", "<<", "#", ":", "-", "?", "|", ">", "'", `"`, `\`, "%", "@", "`", "&", "*", "!", "[", "{", ",", "=", "~", "/w==",
		"\u0085", "\u00a0", "\u2028", "\u2029", "\ufeff", "\ufffe", "\x00", "\x7f", "\u00e9", "\U0001f600",
		"", "a", "0", "1", "null", "true", "no", "1e3", "0x1", "1:30", "2026-12-30", "---", "...", ": ", " #",
	}
	withOtherBytes := append(slices.Clone(valid), "\xff", "\xc2")
	random := rand.New(rand.NewSource(1))
	textOf := func(parts []string) func() string {
		return func() string {
			var b strings.Builder
			for range random.Intn(6) {
				b.WriteString(parts[random.Intn(len(parts))])
			}
			if random.Intn(50) == 0 {
				b.WriteString(strings.Repeat(b.String(), 100))
			}
			return b.String()
		}
	}
	for range 50 { // about 180 texts in each state
		requireSurvives(t, path, filledState(4, textOf(valid)))
		requireSurvives(t, path, filledState(4, textOf(withOtherBytes)))
	}
}

// Texts of the usual kind look the same in the file as they always did.
func TestFileStoreWritesUsualTextsAsBefore(t *testing.T) {
	texts := []string{
		"orders", "sentio_node-1", "0x8D5e0f1F7a5b0C9be2d4AB0c1ecb7a1f0d3e2c4b", "9f2c", "12345", "0123", "1e5", "0x12", "1.5", "true", "no", "null", "~", "",
		"https://indexer-0.example.com:8443/path?a=b&c=d#e", `{"table_id":"orders.fills","columns":[{"name":"a b","type":"String"}]}`,
		"type User @entity {\n  id: ID!\n  balance: BigInt!\n}\n", "type A {\n\tid: ID!\n}\n\n# end", "two words", " leading", "trailing ", "a: b", "a #b", "- a", "\ttab", "caf\u00e9", "\U0001f600",
	}
	next := 0
	st := filledState(len(texts), func() string { next++; return texts[next%len(texts)] })
	want, err := yaml.Marshal(st)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "state.yaml")
	requireSurvives(t, path, st)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(want), string(got))
}

package auth

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ownershipNamedString string
type ownershipNamedSlice []ownershipNamedString
type ownershipNamedPointer *ownershipNamedSlice
type ownershipMapKey struct {
	Name   ownershipNamedString
	Number int
}
type ownershipExportedValue struct {
	Values    ownershipNamedSlice
	Timestamp time.Time
}
type ownershipPrivateValue struct{ hidden []string }
type ownershipCycleNode struct{ Next *ownershipCycleNode }

func TestMemoryUserMetadataTypes357(t *testing.T) {
	ctx := context.Background()
	store := NewSnapshotMemoryUserStore()
	t.Run("nil and empty", func(t *testing.T) {
		nilUser := &User{ID: "nil", Email: "nil@example.test"}
		emptyUser := &User{ID: "empty", Email: "empty@example.test", Roles: []string{}, Permissions: []string{}, Metadata: map[string]any{}}
		for _, user := range []*User{nilUser, emptyUser} {
			require.NoError(t, store.CreateUser(ctx, user))
			got, err := store.GetUser(ctx, user.ID)
			require.NoError(t, err)
			assert.Equal(t, user, got)
			assert.Equal(t, user.Metadata == nil, got.Metadata == nil)
			assert.Equal(t, user.Roles == nil, got.Roles == nil)
			assert.Equal(t, user.Permissions == nil, got.Permissions == nil)
		}
	})
	t.Run("typed values and shared acyclic", func(t *testing.T) {
		named := ownershipNamedSlice{"original"}
		ptr := ownershipNamedPointer(&named)
		stamp := time.Date(2020, 1, 2, 3, 4, 5, 0, time.FixedZone("test", 3600))
		key := ownershipMapKey{"key", 7}
		raw := json.RawMessage(`{"test":1}`)
		typed := map[ownershipMapKey]ownershipExportedValue{key: {Values: named, Timestamp: stamp}}
		ifaceKey := map[any]any{ownershipNamedString("key"): named}
		user := &User{ID: "typed", Email: "typed@example.test", Metadata: map[string]any{
			"nil": nil, "nil_map": map[string]any(nil), "nil_slice": ownershipNamedSlice(nil), "nil_ptr": ownershipNamedPointer(nil),
			"empty_map": map[string]any{}, "empty_slice": ownershipNamedSlice{},
			"number": json.Number("3.25"), "named": named, "pointer": ptr, "array": [1]ownershipNamedSlice{named},
			"typed_map": typed, "iface_key": ifaceKey, "time": stamp, "raw": raw,
		}}
		require.NoError(t, store.CreateUser(ctx, user))
		named[0] = "input mutation"
		raw[0] = '['
		got, err := store.GetUser(ctx, user.ID)
		require.NoError(t, err)
		assert.Nil(t, got.Metadata["nil"])
		assert.Equal(t, map[string]any(nil), got.Metadata["nil_map"])
		assert.Equal(t, ownershipNamedSlice(nil), got.Metadata["nil_slice"])
		assert.Equal(t, ownershipNamedPointer(nil), got.Metadata["nil_ptr"])
		assert.Equal(t, map[string]any{}, got.Metadata["empty_map"])
		assert.Equal(t, ownershipNamedSlice{}, got.Metadata["empty_slice"])
		assert.Equal(t, json.Number("3.25"), got.Metadata["number"])
		assert.Equal(t, ownershipNamedSlice{"original"}, got.Metadata["named"])
		assert.Equal(t, ownershipNamedSlice{"original"}, *got.Metadata["pointer"].(ownershipNamedPointer))
		assert.Equal(t, [1]ownershipNamedSlice{{"original"}}, got.Metadata["array"])
		assert.Equal(t, ownershipExportedValue{Values: ownershipNamedSlice{"original"}, Timestamp: stamp}, got.Metadata["typed_map"].(map[ownershipMapKey]ownershipExportedValue)[key])
		assert.Equal(t, ownershipNamedSlice{"original"}, got.Metadata["iface_key"].(map[any]any)[ownershipNamedString("key")])
		assert.Equal(t, stamp, got.Metadata["time"])
		assert.Equal(t, json.RawMessage(`{"test":1}`), got.Metadata["raw"])
		got.Metadata["named"].(ownershipNamedSlice)[0] = "output mutation"
		(*got.Metadata["pointer"].(ownershipNamedPointer))[0] = "output pointer mutation"
		got.Metadata["typed_map"].(map[ownershipMapKey]ownershipExportedValue)[key].Values[0] = "output map mutation"
		got.Metadata["raw"].(json.RawMessage)[0] = '['
		again, err := store.GetUserByEmail(ctx, user.Email)
		require.NoError(t, err)
		assert.Equal(t, ownershipNamedSlice{"original"}, again.Metadata["named"])
		assert.Equal(t, ownershipNamedSlice{"original"}, *again.Metadata["pointer"].(ownershipNamedPointer))
		assert.Equal(t, ownershipNamedSlice{"original"}, again.Metadata["typed_map"].(map[ownershipMapKey]ownershipExportedValue)[key].Values)
		assert.Equal(t, json.RawMessage(`{"test":1}`), again.Metadata["raw"])
	})
}

func TestMemoryUserMetadataRefusal357(t *testing.T) {
	ctx := context.Background()
	cyclicMap := map[string]any{}
	cyclicMap["self"] = cyclicMap
	cyclicSlice := make([]any, 1)
	cyclicSlice[0] = cyclicSlice
	cyclicPointer := &ownershipCycleNode{}
	cyclicPointer.Next = cyclicPointer
	var deep any = "leaf"
	for range userMetadataMaxDepth + 1 {
		deep = []any{deep}
	}
	target := 1
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"map cycle", cyclicMap}, {"slice cycle", cyclicSlice}, {"pointer cycle", cyclicPointer},
		{"func", func() {}}, {"nil func", (func())(nil)}, {"chan", make(chan int)}, {"unsafe pointer", unsafe.Pointer(&target)},
		{"private fields", ownershipPrivateValue{[]string{"sensitive marker"}}},
		{"pointer key", map[*int]any{&target: "value"}},
		{"interface pointer key", map[any]any{&target: "value"}},
		{"depth", deep}, {"visits", make([]struct{}, userMetadataMaxVisits+1)},
		{"allocation", new([userMetadataMaxBytes + 1]byte)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewSnapshotMemoryUserStore()
			baseline := &User{ID: "existing", Email: "existing@example.test", Metadata: map[string]any{"ordinary": "stored"}}
			require.NoError(t, store.CreateUser(ctx, baseline))
			created := &User{ID: "new", Email: "new@example.test", Metadata: map[string]any{"sensitive-key": tc.value}}
			beforeCreate := *created
			err := store.CreateUser(ctx, created)
			require.ErrorIs(t, err, ErrInvalidUserMetadata)
			assert.Equal(t, "invalid user metadata snapshot", err.Error())
			assert.Equal(t, beforeCreate.CreatedAt, created.CreatedAt)
			assert.Equal(t, beforeCreate.UpdatedAt, created.UpdatedAt)
			_, err = store.GetUser(ctx, created.ID)
			assert.ErrorIs(t, err, ErrUserNotFound)
			update := &User{ID: baseline.ID, Email: "changed@example.test", CreatedAt: baseline.CreatedAt, UpdatedAt: baseline.UpdatedAt, Metadata: created.Metadata}
			err = store.UpdateUser(ctx, update)
			require.ErrorIs(t, err, ErrInvalidUserMetadata)
			assert.Equal(t, baseline.UpdatedAt, update.UpdatedAt)
			got, err := store.GetUser(ctx, baseline.ID)
			require.NoError(t, err)
			assert.Equal(t, baseline, got)
			_, err = store.GetUserByEmail(ctx, update.Email)
			assert.ErrorIs(t, err, ErrUserNotFound)
		})
	}
}

func TestMemoryUserEmailCompatibility357(t *testing.T) {
	ctx := context.Background()
	store := NewSnapshotMemoryUserStore()
	for _, u := range []*User{{ID: "a", Email: "Case@example.test"}, {ID: "b", Email: "case@example.test"}, {ID: "c", Email: ""}} {
		require.NoError(t, store.CreateUser(ctx, u))
	}
	candidate := &User{ID: "b", Email: ""}
	require.ErrorIs(t, store.UpdateUser(ctx, candidate), ErrUserAlreadyExists)
	candidate.Email = "case@example.test"
	require.NoError(t, store.UpdateUser(ctx, candidate))
	got, err := store.GetUserByEmail(ctx, "Case@example.test")
	require.NoError(t, err)
	assert.Equal(t, "a", got.ID)
	got, err = store.GetUserByEmail(ctx, "case@example.test")
	require.NoError(t, err)
	assert.Equal(t, "b", got.ID)
	got, err = store.GetUserByEmail(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, "c", got.ID)
}

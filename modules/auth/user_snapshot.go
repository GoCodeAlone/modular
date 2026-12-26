package auth

import (
	"reflect"
	"slices"
	"time"
)

// The memory store owns immutable snapshots. The metadata copy deliberately
// supports a bounded conventional Go value tree rather than arbitrary object
// graphs; no caller-owned mutable value may remain reachable from a snapshot.
const (
	userMetadataMaxDepth  = 64
	userMetadataMaxVisits = 100_000
	// Conservative accumulated value storage estimate; container overhead is
	// not an exact heap measurement. This prevents oversized typed allocation
	// before traversal can enforce the visit bound.
	userMetadataMaxBytes = 8 << 20
)

var userMetadataTimeType = reflect.TypeFor[time.Time]()

type metadataReference struct {
	typ reflect.Type
	ptr uintptr
	len int // distinguish overlapping slices with different extents
}

type userMetadataCopier struct {
	active map[metadataReference]struct{}
	visits int
	bytes  uintptr
}

func cloneMemoryUser(user *User) (*User, error) {
	snapshot := *user
	snapshot.Roles = slices.Clone(user.Roles)
	snapshot.Permissions = slices.Clone(user.Permissions)
	if user.LastLoginAt != nil {
		login := *user.LastLoginAt
		snapshot.LastLoginAt = &login
	}
	if user.Metadata != nil {
		copier := userMetadataCopier{active: make(map[metadataReference]struct{})}
		metadata, err := copier.copy(reflect.ValueOf(user.Metadata), 0, false)
		if err != nil {
			return nil, err
		}
		snapshot.Metadata = metadata.Interface().(map[string]any)
	}
	return &snapshot, nil
}

// reserve is called before allocating a typed collection. Count and size are
// checked without overflowing and descendants are charged independently.
func (c *userMetadataCopier) reserve(count int, size uintptr) bool {
	if count > userMetadataMaxVisits-c.visits {
		return false
	}
	if size != 0 && uintptr(count) > (userMetadataMaxBytes-c.bytes)/size {
		return false
	}
	c.bytes += uintptr(count) * size
	return true
}

func (c *userMetadataCopier) enter(v reflect.Value) (metadataReference, bool) {
	ref := metadataReference{typ: v.Type(), ptr: v.Pointer()}
	if v.Kind() == reflect.Slice {
		ref.len = v.Len()
	}
	if _, exists := c.active[ref]; exists {
		return ref, false
	}
	c.active[ref] = struct{}{}
	return ref, true
}

// copy preserves dynamic types and typed nil values. Keys must be value-only
// so cloning cannot change map lookup identity. The active-path set detects
// cycles without rejecting shared acyclic values; identity sharing itself is
// intentionally not preserved between independently detached descendants.
func (c *userMetadataCopier) copy(v reflect.Value, depth int, key bool) (reflect.Value, error) {
	var invalid reflect.Value
	c.visits++
	if !v.IsValid() || depth > userMetadataMaxDepth || c.visits > userMetadataMaxVisits {
		return invalid, ErrInvalidUserMetadata
	}
	// time.Time is an immutable value.
	if v.Type() == userMetadataTimeType {
		return v, nil
	}
	switch v.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return v, nil
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type()), nil
		}
		item, err := c.copy(v.Elem(), depth+1, key)
		if err != nil {
			return invalid, err
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(item)
		return out, nil
	case reflect.Pointer, reflect.Slice, reflect.Map:
		if key {
			return invalid, ErrInvalidUserMetadata
		}
		if v.IsNil() {
			return reflect.Zero(v.Type()), nil
		}
		ref, ok := c.enter(v)
		if !ok {
			return invalid, ErrInvalidUserMetadata
		}
		defer delete(c.active, ref)
		if v.Kind() == reflect.Pointer {
			if !c.reserve(1, v.Type().Elem().Size()) {
				return invalid, ErrInvalidUserMetadata
			}
			item, err := c.copy(v.Elem(), depth+1, false)
			if err != nil {
				return invalid, err
			}
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(item)
			// New returns the unnamed pointer type for a named pointer.
			return out.Convert(v.Type()), nil
		}
		if v.Kind() == reflect.Slice {
			if !c.reserve(v.Len(), v.Type().Elem().Size()) {
				return invalid, ErrInvalidUserMetadata
			}
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := range v.Len() {
				item, err := c.copy(v.Index(i), depth+1, false)
				if err != nil {
					return invalid, err
				}
				out.Index(i).Set(item)
			}
			return out, nil
		}
		// The only remaining reference kind is Map.
		if v.Len() > (userMetadataMaxVisits-c.visits)/2 || !c.reserve(v.Len(), v.Type().Key().Size()) || !c.reserve(v.Len(), v.Type().Elem().Size()) {
			return invalid, ErrInvalidUserMetadata
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for entry := v.MapRange(); entry.Next(); {
			k, err := c.copy(entry.Key(), depth+1, true)
			if err != nil {
				return invalid, err
			}
			item, err := c.copy(entry.Value(), depth+1, false)
			if err != nil {
				return invalid, err
			}
			out.SetMapIndex(k, item)
		}
		return out, nil
	case reflect.Array:
		if !c.reserve(v.Len(), v.Type().Elem().Size()) {
			return invalid, ErrInvalidUserMetadata
		}
		out := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			item, err := c.copy(v.Index(i), depth+1, key)
			if err != nil {
				return invalid, err
			}
			out.Index(i).Set(item)
		}
		return out, nil
	case reflect.Struct:
		if !c.reserve(1, v.Type().Size()) || v.NumField() > userMetadataMaxVisits-c.visits {
			return invalid, ErrInvalidUserMetadata
		}
		out := reflect.New(v.Type()).Elem()
		for i := range v.NumField() {
			if !v.Type().Field(i).IsExported() {
				return invalid, ErrInvalidUserMetadata
			}
			item, err := c.copy(v.Field(i), depth+1, key)
			if err != nil {
				return invalid, err
			}
			out.Field(i).Set(item)
		}
		return out, nil
	case reflect.Invalid, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		// Opaque or non-copyable values must not be silently aliased or lossy.
		return invalid, ErrInvalidUserMetadata
	}
	return invalid, ErrInvalidUserMetadata
}

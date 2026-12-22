package feeders

import (
	"fmt"
	"reflect"
	"strings"
)

// Static errors for err113 compliance
var (
	ErrInstancesMustBeMap = fmt.Errorf("instances must be a map")
)

// InstancePrefixFunc is a function that generates a prefix for an instance key
type InstancePrefixFunc func(instanceKey string) string

// InstanceAwareEnvFeeder is a feeder that can handle environment variables for multiple instances
// of the same configuration type using instance-specific prefixes with field tracking support
type InstanceAwareEnvFeeder struct {
	prefixFunc   InstancePrefixFunc
	verboseDebug bool
	logger       interface {
		Debug(msg string, args ...any)
	}
	ft FieldTrackerHolder
}

// Ensure InstanceAwareEnvFeeder implements all required interfaces
var _ interface {
	Feed(interface{}) error
	FeedKey(string, interface{}) error
	FeedInstances(interface{}) error
	SetVerboseDebug(bool, interface{ Debug(msg string, args ...any) })
} = (*InstanceAwareEnvFeeder)(nil)

// NewInstanceAwareEnvFeeder creates a new instance-aware environment variable feeder
func NewInstanceAwareEnvFeeder(prefixFunc InstancePrefixFunc) *InstanceAwareEnvFeeder {
	return &InstanceAwareEnvFeeder{
		prefixFunc:   prefixFunc,
		verboseDebug: false,
		logger:       nil,
	}
}

// SetVerboseDebug enables or disables verbose debug logging
func (f *InstanceAwareEnvFeeder) SetVerboseDebug(enabled bool, logger interface{ Debug(msg string, args ...any) }) {
	f.verboseDebug = enabled
	f.logger = logger
	if enabled && logger != nil {
		f.logger.Debug("Verbose instance-aware environment feeder debugging enabled")
	}
}

// SetFieldTracker sets the field tracker for this feeder
func (f *InstanceAwareEnvFeeder) SetFieldTracker(tracker FieldTracker) {
	f.ft.Set(tracker)
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Field tracker set", "hasTracker", tracker != nil)
	}
}

// Feed implements the basic Feeder interface for single instances (backward compatibility)
func (f *InstanceAwareEnvFeeder) Feed(structure interface{}) error {
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Starting feed process (single instance)", "structureType", reflect.TypeOf(structure))
	}

	inputType := reflect.TypeOf(structure)
	if inputType == nil {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure type is nil")
		}
		return ErrEnvInvalidStructure
	}

	if inputType.Kind() != reflect.Pointer {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure is not a pointer", "kind", inputType.Kind())
		}
		return ErrEnvInvalidStructure
	}

	if inputType.Elem().Kind() != reflect.Struct {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure element is not a struct", "elemKind", inputType.Elem().Kind())
		}
		return ErrEnvInvalidStructure
	}

	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Feeding single instance with no prefix")
	}

	// For single instance, use no prefix
	err := f.feedStructWithPrefix(reflect.ValueOf(structure).Elem(), "", "")

	if f.verboseDebug && f.logger != nil {
		if err != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Single instance feed completed with error", "errorType", fmt.Sprintf("%T", err))
		} else {
			f.logger.Debug("InstanceAwareEnvFeeder: Single instance feed completed successfully")
		}
	}

	return err
}

// FeedKey implements the ComplexFeeder interface for instance-specific feeding
func (f *InstanceAwareEnvFeeder) FeedKey(instanceKey string, structure interface{}) error {
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Starting FeedKey process", "instancePresent", instanceKey != "", "structureType", reflect.TypeOf(structure))
	}

	inputType := reflect.TypeOf(structure)
	if inputType == nil {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure type is nil", "instancePresent", instanceKey != "")
		}
		return ErrEnvInvalidStructure
	}

	if inputType.Kind() != reflect.Pointer {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure is not a pointer", "instancePresent", instanceKey != "", "kind", inputType.Kind())
		}
		return ErrEnvInvalidStructure
	}

	if inputType.Elem().Kind() != reflect.Struct {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Structure element is not a struct", "instancePresent", instanceKey != "", "elemKind", inputType.Elem().Kind())
		}
		return ErrEnvInvalidStructure
	}

	// Generate prefix for this instance
	prefix := ""
	if f.prefixFunc != nil {
		prefix = f.prefixFunc(instanceKey)
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Generated prefix for instance", "instancePresent", instanceKey != "", "prefixPresent", prefix != "")
		}
	} else if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: No prefix function configured, using empty prefix", "instancePresent", instanceKey != "")
	}

	err := f.feedStructWithPrefix(reflect.ValueOf(structure).Elem(), prefix, instanceKey)

	if f.verboseDebug && f.logger != nil {
		if err != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: FeedKey completed with error", "instancePresent", instanceKey != "", "prefixPresent", prefix != "", "errorType", fmt.Sprintf("%T", err))
		} else {
			f.logger.Debug("InstanceAwareEnvFeeder: FeedKey completed successfully", "instancePresent", instanceKey != "", "prefixPresent", prefix != "")
		}
	}

	return err
}

// FeedInstances feeds multiple instances of the same configuration type
func (f *InstanceAwareEnvFeeder) FeedInstances(instances interface{}) error {
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Starting FeedInstances process", "instancesType", reflect.TypeOf(instances))
	}

	instancesValue := reflect.ValueOf(instances)
	if instancesValue.Kind() != reflect.Map {
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Instances is not a map", "kind", instancesValue.Kind())
		}
		return ErrInstancesMustBeMap
	}

	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Processing map instances", "instanceCount", instancesValue.Len())
	}

	// Iterate through map entries
	for _, key := range instancesValue.MapKeys() {
		instanceKey := key.String()
		instance := instancesValue.MapIndex(key)

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Processing instance", "instancePresent", instanceKey != "", "instanceType", instance.Type())
		}

		var instancePtr interface{}
		var needsMapUpdate bool

		// Handle both pointer and non-pointer map values
		if instance.Kind() == reflect.Pointer {
			// Map values are already pointers - use them directly
			instancePtr = instance.Interface()
			needsMapUpdate = false // No need to update map since we're modifying the original pointer

			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Instance is already a pointer", "instancePresent", instanceKey != "")
			}
		} else {
			// Map values are structs - create pointers to them for modification
			tempPtr := reflect.New(instance.Type())
			tempPtr.Elem().Set(instance)
			instancePtr = tempPtr.Interface()
			needsMapUpdate = true // Need to update map with modified value

			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Created pointer to struct", "instancePresent", instanceKey != "")
			}
		}

		// Feed this instance with its specific prefix
		if err := f.FeedKey(instanceKey, instancePtr); err != nil {
			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Failed to feed instance", "instancePresent", instanceKey != "", "errorType", fmt.Sprintf("%T", err))
			}
			return fmt.Errorf("failed to feed instance '%s': %w", instanceKey, err)
		}

		// Update the map with the modified instance if needed
		if needsMapUpdate {
			instancesValue.SetMapIndex(key, reflect.ValueOf(instancePtr).Elem())
		}

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Successfully fed instance", "instancePresent", instanceKey != "", "needsMapUpdate", needsMapUpdate)
		}
	}

	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: FeedInstances completed successfully")
	}

	return nil
}

// feedStructWithPrefix feeds a struct with environment variables using the specified prefix
func (f *InstanceAwareEnvFeeder) feedStructWithPrefix(rv reflect.Value, prefix, instanceKey string) error {
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Starting feedStructWithPrefix", "structType", rv.Type(), "prefixPresent", prefix != "", "instancePresent", instanceKey != "")
	}
	return f.processStructFieldsWithPrefix(rv, prefix, "", instanceKey)
}

// processStructFieldsWithPrefix iterates through struct fields with prefix
func (f *InstanceAwareEnvFeeder) processStructFieldsWithPrefix(rv reflect.Value, prefix, parentPath, instanceKey string) error {
	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Processing struct fields", "structType", rv.Type(), "numFields", rv.NumField(), "prefixPresent", prefix != "", "parentPathPresent", parentPath != "", "instancePresent", instanceKey != "")
	}

	for i := 0; i < rv.NumField(); i++ {
		field := rv.Field(i)
		fieldType := rv.Type().Field(i)

		// Build field path
		fieldPath := fieldType.Name
		if parentPath != "" {
			fieldPath = parentPath + "." + fieldType.Name
		}

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Processing field", "fieldName", fieldType.Name, "fieldType", fieldType.Type, "fieldKind", field.Kind(), "prefixPresent", prefix != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
		}

		if err := f.processFieldWithPrefix(field, &fieldType, prefix, fieldPath, instanceKey); err != nil {
			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Field processing failed", "fieldName", fieldType.Name, "prefixPresent", prefix != "", "errorType", fmt.Sprintf("%T", err))
			}
			return fmt.Errorf("error in field '%s': %w", fieldType.Name, err)
		}

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Field processing completed", "fieldName", fieldType.Name, "prefixPresent", prefix != "")
		}
	}
	return nil
}

// processFieldWithPrefix handles a single struct field with prefix
func (f *InstanceAwareEnvFeeder) processFieldWithPrefix(field reflect.Value, fieldType *reflect.StructField, prefix, fieldPath, instanceKey string) error {
	// Handle nested structs
	switch field.Kind() {
	case reflect.Struct:
		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Processing nested struct", "fieldName", fieldType.Name, "structType", field.Type(), "prefixPresent", prefix != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
		}
		return f.processStructFieldsWithPrefix(field, prefix, fieldPath, instanceKey)
	case reflect.Pointer:
		if !field.IsZero() && field.Elem().Kind() == reflect.Struct {
			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Processing nested struct pointer", "fieldName", fieldType.Name, "structType", field.Elem().Type(), "prefixPresent", prefix != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
			}
			return f.processStructFieldsWithPrefix(field.Elem(), prefix, fieldPath, instanceKey)
		}
	case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16,
		reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16,
		reflect.Uint32, reflect.Uint64, reflect.Uintptr, reflect.Float32, reflect.Float64,
		reflect.Complex64, reflect.Complex128, reflect.Array, reflect.Chan, reflect.Func,
		reflect.Interface, reflect.Map, reflect.Slice, reflect.String, reflect.UnsafePointer:
		// Check for env tag for primitive types and other non-struct types
		if envTag, exists := fieldType.Tag.Lookup("env"); exists {
			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Found env tag", "fieldName", fieldType.Name, "envTag", envTag, "prefixPresent", prefix != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
			}
			return f.setFieldFromEnvWithPrefix(field, envTag, prefix, fieldType.Name, fieldPath, instanceKey)
		} else if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: No env tag found", "fieldName", fieldType.Name, "prefixPresent", prefix != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
		}
	}

	return nil
}

// setFieldFromEnvWithPrefix sets a field value from an environment variable with prefix and field tracking
func (f *InstanceAwareEnvFeeder) setFieldFromEnvWithPrefix(field reflect.Value, envTag, prefix, fieldName, fieldPath, instanceKey string) error {
	// Build environment variable name with prefix
	envName := strings.ToUpper(envTag)
	if prefix != "" {
		envName = strings.ToUpper(prefix) + envName
	}

	// Track what we're searching for
	searchKeys := []string{envName}

	if f.verboseDebug && f.logger != nil {
		f.logger.Debug("InstanceAwareEnvFeeder: Looking up environment variable", "envNamePresent", envName != "", "envTag", envTag, "prefixPresent", prefix != "", "fieldName", fieldName, "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
	}

	// Get and apply environment variable if exists
	catalog := GetGlobalEnvCatalog()
	envValue, exists := catalog.Get(envName)
	if exists && envValue != "" {
		if f.verboseDebug && f.logger != nil {
			source := catalog.GetSource(envName)
			f.logger.Debug("InstanceAwareEnvFeeder: Environment variable found", "envNamePresent", envName != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "", "sourceKind", configSourceKind(source))
		}

		err := setFieldValue(field, envValue)
		if err != nil {
			if f.verboseDebug && f.logger != nil {
				f.logger.Debug("InstanceAwareEnvFeeder: Failed to set field value", "envNamePresent", envName != "", "errorType", fmt.Sprintf("%T", err), "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
			}
			return err
		}

		// Record field population if tracker is available
		f.ft.Record(FieldPopulation{
			FieldPath:   fieldPath,
			FieldName:   fieldName,
			FieldType:   field.Type().String(),
			FeederType:  "*feeders.InstanceAwareEnvFeeder",
			SourceType:  "env",
			SourceKey:   envName,
			Value:       field.Interface(),
			InstanceKey: instanceKey,
			SearchKeys:  searchKeys,
			FoundKey:    envName,
		})

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Successfully set field value", "envNamePresent", envName != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
		}
	} else {
		// Record that we searched but didn't find
		f.ft.Record(FieldPopulation{
			FieldPath:   fieldPath,
			FieldName:   fieldName,
			FieldType:   field.Type().String(),
			FeederType:  "*feeders.InstanceAwareEnvFeeder",
			SourceType:  "env",
			SourceKey:   "",
			Value:       nil,
			InstanceKey: instanceKey,
			SearchKeys:  searchKeys,
			FoundKey:    "",
		})

		if f.verboseDebug && f.logger != nil {
			f.logger.Debug("InstanceAwareEnvFeeder: Environment variable not found or empty", "envNamePresent", envName != "", "pathPresent", fieldPath != "", "instancePresent", instanceKey != "")
		}
	}

	return nil
}

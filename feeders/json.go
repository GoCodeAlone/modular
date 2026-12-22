package feeders

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"
)

// Feeder interface for common operations
type Feeder interface {
	Feed(target interface{}) error
}

// feedKey is a common helper function for extracting specific keys from config files
func feedKey(
	feeder Feeder,
	key string,
	target interface{},
	marshalFunc func(interface{}) ([]byte, error),
	unmarshalFunc func([]byte, interface{}) error,
	fileType string,
) error {
	// Create a temporary map to hold all data
	var allData map[string]interface{}

	// Use the feeder to read the file
	if err := feeder.Feed(&allData); err != nil {
		return fmt.Errorf("failed to read %s: %w", fileType, err)
	}

	// Look for the specific key
	value, exists := allData[key]
	if !exists {
		return nil
	}

	// Remarshal and unmarshal to handle type conversions
	valueBytes, err := marshalFunc(value)
	if err != nil {
		return fmt.Errorf("failed to marshal %s data: %w", fileType, err)
	}

	if err = unmarshalFunc(valueBytes, target); err != nil {
		return fmt.Errorf("failed to unmarshal %s data: %w", fileType, err)
	}

	return nil
}

// JSONFeeder is a feeder that reads JSON files with optional verbose debug logging
type JSONFeeder struct {
	Path         string
	verboseDebug bool
	logger       interface {
		Debug(msg string, args ...any)
	}
	ft       FieldTrackerHolder
	priority int
}

// NewJSONFeeder creates a new JSONFeeder that reads from the specified JSON file
func NewJSONFeeder(filePath string) *JSONFeeder {
	return &JSONFeeder{
		Path:         filePath,
		verboseDebug: false,
		logger:       nil,
		priority:     0, // Default priority
	}
}

// WithPriority sets the priority for this feeder and returns the feeder for chaining.
// Higher priority values mean the feeder will be applied later, allowing it to override
// values from lower priority feeders.
func (j *JSONFeeder) WithPriority(priority int) *JSONFeeder {
	j.priority = priority
	return j
}

// Priority returns the priority value for this feeder.
func (j *JSONFeeder) Priority() int {
	return j.priority
}

// SetVerboseDebug enables or disables verbose debug logging
func (j *JSONFeeder) SetVerboseDebug(enabled bool, logger interface{ Debug(msg string, args ...any) }) {
	j.verboseDebug = enabled
	j.logger = logger
	if enabled && logger != nil {
		j.logger.Debug("Verbose JSON feeder debugging enabled")
	}
}

// Feed reads the JSON file and populates the provided structure
func (j *JSONFeeder) Feed(structure interface{}) error {
	if j.verboseDebug && j.logger != nil {
		j.logger.Debug("JSONFeeder: Starting feed process", "filePathPresent", j.Path != "", "structureType", reflect.TypeOf(structure))
	}

	// Always use custom parsing logic for consistency
	err := j.feedWithTracking(structure)

	if j.verboseDebug && j.logger != nil {
		if err != nil {
			j.logger.Debug("JSONFeeder: Feed completed with error", "filePathPresent", j.Path != "", "errorType", fmt.Sprintf("%T", err))
		} else {
			j.logger.Debug("JSONFeeder: Feed completed successfully", "filePathPresent", j.Path != "")
		}
	}
	if err != nil {
		return fmt.Errorf("json feed error: %w", err)
	}
	return nil
}

// FeedKey reads a JSON file and extracts a specific key
func (j *JSONFeeder) FeedKey(key string, target interface{}) error {
	if j.verboseDebug && j.logger != nil {
		j.logger.Debug("JSONFeeder: Starting FeedKey process", "filePathPresent", j.Path != "", "keyPresent", key != "", "targetType", reflect.TypeOf(target))
	}

	err := feedKey(j, key, target, json.Marshal, json.Unmarshal, "JSON file")

	if j.verboseDebug && j.logger != nil {
		if err != nil {
			j.logger.Debug("JSONFeeder: FeedKey completed with error", "filePathPresent", j.Path != "", "keyPresent", key != "", "errorType", fmt.Sprintf("%T", err))
		} else {
			j.logger.Debug("JSONFeeder: FeedKey completed successfully", "filePathPresent", j.Path != "", "keyPresent", key != "")
		}
	}
	return err
}

// SetFieldTracker sets the field tracker for recording field populations
func (j *JSONFeeder) SetFieldTracker(tracker FieldTracker) {
	j.ft.Set(tracker)
}

// feedWithTracking reads the JSON file and populates the provided structure with field tracking
func (j *JSONFeeder) feedWithTracking(structure interface{}) error {
	// Read and parse the JSON file manually for consistent behavior
	data, err := os.ReadFile(j.Path)
	if err != nil {
		return fmt.Errorf("failed to read JSON file %s: %w", j.Path, err)
	}

	var jsonData map[string]interface{}
	if err := json.Unmarshal(data, &jsonData); err != nil {
		return fmt.Errorf("failed to parse JSON file %s: %w", j.Path, err)
	}

	// Check if we're dealing with a struct pointer
	structValue := reflect.ValueOf(structure)
	if structValue.Kind() != reflect.Pointer || structValue.Elem().Kind() != reflect.Struct {
		// Not a struct pointer, fall back to standard JSON unmarshaling
		if j.verboseDebug && j.logger != nil {
			j.logger.Debug("JSONFeeder: Not a struct pointer, using standard JSON unmarshaling", "structureType", reflect.TypeOf(structure))
		}
		if err := json.Unmarshal(data, structure); err != nil {
			return fmt.Errorf("failed to unmarshal JSON data: %w", err)
		}
		return nil
	}

	// Process the structure with field tracking
	return j.processStructFields(reflect.ValueOf(structure).Elem(), jsonData, "")
}

// processStructFields iterates through struct fields and populates them from JSON data
func (j *JSONFeeder) processStructFields(rv reflect.Value, jsonData map[string]interface{}, fieldPrefix string) error {
	structType := rv.Type()

	for i := 0; i < rv.NumField(); i++ {
		field := rv.Field(i)
		fieldType := structType.Field(i)

		// Skip unexported fields
		if !field.CanSet() {
			continue
		}

		// Get JSON tag or use field name
		jsonTag := fieldType.Tag.Get("json")
		var jsonKey string

		if jsonTag == "" {
			// No JSON tag, use field name
			jsonKey = fieldType.Name
		} else if jsonTag == "-" {
			// Explicitly skipped
			continue
		} else {
			// Handle json tag with options (e.g., "field,omitempty")
			jsonKey = strings.Split(jsonTag, ",")[0]
			if jsonKey == "" {
				jsonKey = fieldType.Name
			}
		}

		fieldPath := fieldType.Name // Use struct field name for path
		if fieldPrefix != "" {
			fieldPath = fieldPrefix + "." + fieldType.Name
		}

		// Check if this key exists in the JSON data
		if value, exists := jsonData[jsonKey]; exists {
			if j.verboseDebug && j.logger != nil {
				j.logger.Debug("JSONFeeder: Setting field", "fieldName", fieldType.Name, "fieldType", fieldType.Type)
			}
			if err := j.processField(field, fieldType, value, fieldPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// processField processes a single field, handling nested structs, slices, and basic types
func (j *JSONFeeder) processField(field reflect.Value, fieldType reflect.StructField, value interface{}, fieldPath string) error {
	fieldKind := field.Kind()

	switch fieldKind {
	case reflect.Pointer:
		// Handle pointer types
		return j.setPointerFromJSON(field, value, fieldPath)

	case reflect.Struct:
		// Handle nested structs
		if nestedMap, ok := value.(map[string]interface{}); ok {
			return j.processStructFields(field, nestedMap, fieldPath)
		}
		return wrapJSONMapError(fieldPath, value)

	case reflect.Slice:
		// Handle slices
		return j.setSliceFromJSON(field, value, fieldPath)

	case reflect.Array:
		// Handle arrays
		return j.setArrayFromJSON(field, value, fieldPath)

	case reflect.Map:
		// Handle maps
		if mapData, ok := value.(map[string]interface{}); ok {
			return j.setMapFromJSON(field, mapData, fieldType.Name, fieldPath)
		}
		return wrapJSONMapError(fieldPath, value)

	case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
		reflect.Chan, reflect.Func, reflect.Interface, reflect.String,
		reflect.UnsafePointer:
		// Handle basic types and unsupported types
		return j.setFieldFromJSON(field, value, fieldPath)

	default:
		// Handle any remaining types
		return j.setFieldFromJSON(field, value, fieldPath)
	}
}

// setFieldFromJSON sets a field value from JSON data with type conversion
func (j *JSONFeeder) setFieldFromJSON(field reflect.Value, value interface{}, fieldPath string) error {
	// Special handling for time.Duration
	if field.Type() == reflect.TypeOf(time.Duration(0)) {
		if str, ok := value.(string); ok {
			duration, err := time.ParseDuration(str)
			if err != nil {
				return fmt.Errorf("cannot convert string '%s' to time.Duration for field %s: %w", str, fieldPath, err)
			}
			field.Set(reflect.ValueOf(duration))

			// Record field population
			j.ft.Record(FieldPopulation{
				FieldPath:  fieldPath,
				FieldName:  fieldPath,
				FieldType:  field.Type().String(),
				FeederType: "JSONFeeder",
				SourceType: "json_file",
				SourceKey:  fieldPath,
				Value:      duration,
				SearchKeys: []string{fieldPath},
				FoundKey:   fieldPath,
			})
			return nil
		}
		return wrapJSONConvertError(value, field.Type().String(), fieldPath)
	}

	// Convert and set the value
	convertedValue := reflect.ValueOf(value)
	if convertedValue.Type().ConvertibleTo(field.Type()) {
		field.Set(convertedValue.Convert(field.Type()))

		// Record field population
		j.ft.Record(FieldPopulation{
			FieldPath:  fieldPath,
			FieldName:  fieldPath,
			FieldType:  field.Type().String(),
			FeederType: "JSONFeeder",
			SourceType: "json_file",
			SourceKey:  fieldPath,
			Value:      value,
			SearchKeys: []string{fieldPath},
			FoundKey:   fieldPath,
		})

		return nil
	}

	return wrapJSONConvertError(value, field.Type().String(), fieldPath)
}

// setPointerFromJSON handles setting pointer fields from JSON data
func (j *JSONFeeder) setPointerFromJSON(field reflect.Value, value interface{}, fieldPath string) error {
	if value == nil {
		// Set nil pointer
		field.Set(reflect.Zero(field.Type()))

		// Record field population
		j.ft.Record(FieldPopulation{
			FieldPath:  fieldPath,
			FieldName:  fieldPath,
			FieldType:  field.Type().String(),
			FeederType: "JSONFeeder",
			SourceType: "json_file",
			SourceKey:  fieldPath,
			Value:      nil,
			SearchKeys: []string{fieldPath},
			FoundKey:   fieldPath,
		})
		return nil
	}

	// Create a new instance of the pointed-to type
	elemType := field.Type().Elem()
	ptrValue := reflect.New(elemType)

	// Special handling for pointer to time.Duration
	if elemType == reflect.TypeOf(time.Duration(0)) {
		if str, ok := value.(string); ok {
			duration, err := time.ParseDuration(str)
			if err != nil {
				return fmt.Errorf("cannot convert string '%s' to time.Duration for field %s: %w", str, fieldPath, err)
			}
			ptrValue.Elem().Set(reflect.ValueOf(duration))
			field.Set(ptrValue)
		} else {
			return wrapJSONConvertError(value, field.Type().String(), fieldPath)
		}
	} else {
		// Handle different element types
		switch elemType.Kind() { //nolint:exhaustive // default case handles all other types
		case reflect.Struct:
			// Handle pointer to struct
			if valueMap, ok := value.(map[string]interface{}); ok {
				if err := j.processStructFields(ptrValue.Elem(), valueMap, fieldPath); err != nil {
					return fmt.Errorf("error processing pointer to struct: %w", err)
				}
				field.Set(ptrValue)
			} else {
				return wrapJSONConvertError(value, field.Type().String(), fieldPath)
			}
		default:
			// Handle pointer to basic type
			convertedValue := reflect.ValueOf(value)
			if convertedValue.Type().ConvertibleTo(elemType) {
				ptrValue.Elem().Set(convertedValue.Convert(elemType))
				field.Set(ptrValue)
			} else {
				return wrapJSONConvertError(value, field.Type().String(), fieldPath)
			}
		}
	}

	// Record field population
	j.ft.Record(FieldPopulation{
		FieldPath:  fieldPath,
		FieldName:  fieldPath,
		FieldType:  field.Type().String(),
		FeederType: "JSONFeeder",
		SourceType: "json_file",
		SourceKey:  fieldPath,
		Value:      value,
		SearchKeys: []string{fieldPath},
		FoundKey:   fieldPath,
	})
	return nil
}

// setArrayFromJSON sets an array field from JSON array data
func (j *JSONFeeder) setArrayFromJSON(field reflect.Value, value interface{}, fieldPath string) error {
	// Handle array values
	if arrayValue, ok := value.([]interface{}); ok {
		arrayType := field.Type()
		elemType := arrayType.Elem()
		arrayLen := arrayType.Len()

		if len(arrayValue) > arrayLen {
			return wrapJSONArraySizeExceeded(fieldPath, len(arrayValue), arrayLen)
		}

		for i, item := range arrayValue {
			elem := field.Index(i)
			convertedItem := reflect.ValueOf(item)

			if convertedItem.Type().ConvertibleTo(elemType) {
				elem.Set(convertedItem.Convert(elemType))
			} else {
				return wrapJSONSliceElementError(item, elemType.String(), fieldPath, i)
			}
		}

		// Record field population for the array
		j.ft.Record(FieldPopulation{
			FieldPath:  fieldPath,
			FieldName:  fieldPath,
			FieldType:  field.Type().String(),
			FeederType: "JSONFeeder",
			SourceType: "json_file",
			SourceKey:  fieldPath,
			Value:      value,
			SearchKeys: []string{fieldPath},
			FoundKey:   fieldPath,
		})

		return nil
	}

	return wrapJSONArrayError(fieldPath, value)
}

// setSliceFromJSON sets a slice field from JSON array data
func (j *JSONFeeder) setSliceFromJSON(field reflect.Value, value interface{}, fieldPath string) error {
	// Handle slice values
	if arrayValue, ok := value.([]interface{}); ok {
		sliceType := field.Type()
		elemType := sliceType.Elem()

		newSlice := reflect.MakeSlice(sliceType, len(arrayValue), len(arrayValue))

		for i, item := range arrayValue {
			elem := newSlice.Index(i)

			// Handle different element types
			switch elemType.Kind() { //nolint:exhaustive // default case handles all other types
			case reflect.Struct:
				// Handle slice of structs
				if itemMap, ok := item.(map[string]interface{}); ok {
					if err := j.processStructFields(elem, itemMap, fmt.Sprintf("%s[%d]", fieldPath, i)); err != nil {
						return fmt.Errorf("error processing slice element %d: %w", i, err)
					}
				} else {
					return wrapJSONSliceElementError(item, elemType.String(), fieldPath, i)
				}
			case reflect.Pointer:
				// Handle slice of pointers
				if item == nil {
					// Set nil pointer
					elem.Set(reflect.Zero(elemType))
				} else if ptrElemType := elemType.Elem(); ptrElemType.Kind() == reflect.Struct {
					// Pointer to struct
					if itemMap, ok := item.(map[string]interface{}); ok {
						ptrValue := reflect.New(ptrElemType)
						if err := j.processStructFields(ptrValue.Elem(), itemMap, fmt.Sprintf("%s[%d]", fieldPath, i)); err != nil {
							return fmt.Errorf("error processing slice pointer element %d: %w", i, err)
						}
						elem.Set(ptrValue)
					} else {
						return wrapJSONSliceElementError(item, elemType.String(), fieldPath, i)
					}
				} else {
					// Pointer to basic type
					convertedItem := reflect.ValueOf(item)
					if convertedItem.Type().ConvertibleTo(ptrElemType) {
						ptrValue := reflect.New(ptrElemType)
						ptrValue.Elem().Set(convertedItem.Convert(ptrElemType))
						elem.Set(ptrValue)
					} else {
						return wrapJSONSliceElementError(item, elemType.String(), fieldPath, i)
					}
				}
			default:
				// Handle basic types
				convertedItem := reflect.ValueOf(item)
				if convertedItem.Type().ConvertibleTo(elemType) {
					elem.Set(convertedItem.Convert(elemType))
				} else {
					return wrapJSONSliceElementError(item, elemType.String(), fieldPath, i)
				}
			}
		}

		field.Set(newSlice)

		// Record field population for the slice
		j.ft.Record(FieldPopulation{
			FieldPath:  fieldPath,
			FieldName:  fieldPath,
			FieldType:  field.Type().String(),
			FeederType: "JSONFeeder",
			SourceType: "json_file",
			SourceKey:  fieldPath,
			Value:      value,
			SearchKeys: []string{fieldPath},
			FoundKey:   fieldPath,
		})

		return nil
	}

	return wrapJSONArrayError(fieldPath, value)
}

// setMapFromJSON sets a map field value from JSON data with support for pointer and value types
func (j *JSONFeeder) setMapFromJSON(field reflect.Value, jsonData map[string]interface{}, fieldName, fieldPath string) error {
	if !field.CanSet() {
		return wrapJSONFieldCannotBeSet(fieldPath)
	}

	mapType := field.Type()
	keyType := mapType.Key()
	valueType := mapType.Elem()

	if j.verboseDebug && j.logger != nil {
		j.logger.Debug("JSONFeeder: Setting map from JSON", "fieldName", fieldName, "mapType", mapType, "keyType", keyType, "valueType", valueType)
	}

	// Create a new map
	newMap := reflect.MakeMap(mapType)

	// Handle different value types
	switch valueType.Kind() {
	case reflect.Struct:
		// Map of structs, like map[string]DBConnection
		for key, value := range jsonData {
			if valueMap, ok := value.(map[string]interface{}); ok {
				// Create a new instance of the struct type
				structValue := reflect.New(valueType).Elem()

				// Process the struct fields
				if err := j.processStructFields(structValue, valueMap, fieldPath+"."+key); err != nil {
					return fmt.Errorf("error processing map entry '%s': %w", key, err)
				}

				// Set the map entry
				keyValue := reflect.ValueOf(key)
				newMap.SetMapIndex(keyValue, structValue)
			} else {
				if j.verboseDebug && j.logger != nil {
					j.logger.Debug("JSONFeeder: Map entry is not a map", "keyPresent", key != "", "valueType", reflect.TypeOf(value))
				}
			}
		}
	case reflect.Pointer:
		// Map of pointers to structs, like map[string]*DBConnection
		elemType := valueType.Elem()
		if elemType.Kind() == reflect.Struct {
			for key, value := range jsonData {
				if value == nil {
					// Handle null values in JSON
					keyValue := reflect.ValueOf(key)
					newMap.SetMapIndex(keyValue, reflect.Zero(valueType)) // Set to nil pointer
					if j.verboseDebug && j.logger != nil {
						j.logger.Debug("JSONFeeder: Set nil pointer for null JSON value", "keyPresent", key != "")
					}
				} else if valueMap, ok := value.(map[string]interface{}); ok {
					// Create a new instance of the struct type
					structValue := reflect.New(elemType).Elem()

					// Process the struct fields
					if err := j.processStructFields(structValue, valueMap, fieldPath+"."+key); err != nil {
						return fmt.Errorf("error processing map entry '%s': %w", key, err)
					}

					// Create a pointer to the struct and set the map entry
					ptrValue := reflect.New(elemType)
					ptrValue.Elem().Set(structValue)
					keyValue := reflect.ValueOf(key)
					newMap.SetMapIndex(keyValue, ptrValue)

					if j.verboseDebug && j.logger != nil {
						j.logger.Debug("JSONFeeder: Successfully processed pointer to struct map entry", "keyPresent", key != "", "structType", elemType)
					}
				} else {
					if j.verboseDebug && j.logger != nil {
						j.logger.Debug("JSONFeeder: Map entry is not a map", "keyPresent", key != "", "valueType", reflect.TypeOf(value))
					}
				}
			}
		} else {
			// Map of pointers to non-struct types - handle direct conversion
			for key, value := range jsonData {
				if value == nil {
					// Handle null values
					keyValue := reflect.ValueOf(key)
					newMap.SetMapIndex(keyValue, reflect.Zero(valueType)) // Set to nil pointer
				} else {
					keyValue := reflect.ValueOf(key)
					valueReflect := reflect.ValueOf(value)

					// Create a new pointer to the element type
					ptrValue := reflect.New(elemType)

					if valueReflect.Type().ConvertibleTo(elemType) {
						convertedValue := valueReflect.Convert(elemType)
						ptrValue.Elem().Set(convertedValue)
						newMap.SetMapIndex(keyValue, ptrValue)
					} else {
						if j.verboseDebug && j.logger != nil {
							j.logger.Debug("JSONFeeder: Cannot convert map value for pointer type", "keyPresent", key != "", "valueType", valueReflect.Type(), "targetType", elemType)
						}
					}
				}
			}
		}
	case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.Array,
		reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.String,
		reflect.UnsafePointer:
		// Map of primitive types - use direct conversion
		for key, value := range jsonData {
			keyValue := reflect.ValueOf(key)
			valueReflect := reflect.ValueOf(value)

			if valueReflect.Type().ConvertibleTo(valueType) {
				convertedValue := valueReflect.Convert(valueType)
				newMap.SetMapIndex(keyValue, convertedValue)
			} else {
				if j.verboseDebug && j.logger != nil {
					j.logger.Debug("JSONFeeder: Cannot convert map value", "keyPresent", key != "", "valueType", valueReflect.Type(), "targetType", valueType)
				}
			}
		}
	default:
		// Map of primitive types - use direct conversion
		for key, value := range jsonData {
			keyValue := reflect.ValueOf(key)
			valueReflect := reflect.ValueOf(value)

			if valueReflect.Type().ConvertibleTo(valueType) {
				convertedValue := valueReflect.Convert(valueType)
				newMap.SetMapIndex(keyValue, convertedValue)
			} else {
				if j.verboseDebug && j.logger != nil {
					j.logger.Debug("JSONFeeder: Cannot convert map value", "keyPresent", key != "", "valueType", valueReflect.Type(), "targetType", valueType)
				}
			}
		}
	}

	// Set the field to the new map
	field.Set(newMap)

	// Record field population if tracker is available
	j.ft.Record(FieldPopulation{
		FieldPath:   fieldPath,
		FieldName:   fieldName,
		FieldType:   field.Type().String(),
		FeederType:  "JSONFeeder",
		SourceType:  "json_file",
		SourceKey:   fieldName, // For maps, use the field name as the source key
		Value:       field.Interface(),
		InstanceKey: "",
		SearchKeys:  []string{fieldName},
		FoundKey:    fieldName,
	})

	if j.verboseDebug && j.logger != nil {
		j.logger.Debug("JSONFeeder: Successfully set map field", "fieldName", fieldName, "mapSize", newMap.Len())
	}

	return nil
}

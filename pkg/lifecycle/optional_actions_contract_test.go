package lifecycle

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestCompressionActionsDistinguishAbsentAndExplicitZeroDays(t *testing.T) {
	var current *Compression
	if !current.IsNull() || !current.IsDaysNull() {
		t.Error("nil current compression reported as present")
	}
	if current = (&Compression{}); current.IsNull() || !current.IsDaysNull() {
		t.Error("explicit zero-day current compression treated as absent")
	}
	current.Days = 2
	if current.IsNull() || current.IsDaysNull() {
		t.Error("nonzero current compression delay treated as absent")
	}
	var noncurrent *NoncurrentVersionCompression
	if !noncurrent.IsNull() || !noncurrent.IsDaysNull() {
		t.Error("nil noncurrent compression reported as present")
	}
	if noncurrent = (&NoncurrentVersionCompression{}); noncurrent.IsNull() || !noncurrent.IsDaysNull() {
		t.Error("explicit zero-day noncurrent compression treated as absent")
	}
	noncurrent.NoncurrentDays = 2
	if noncurrent.IsNull() || noncurrent.IsDaysNull() {
		t.Error("nonzero noncurrent compression delay treated as absent")
	}
}

func TestLifecycleConfigurationEmptyAndSingleTagFilter(t *testing.T) {
	var zero *Configuration
	if !zero.Empty() || !NewConfiguration().Empty() {
		t.Error("zero configuration reported as populated")
	}
	configuration := NewConfiguration()
	configuration.Rules = append(configuration.Rules, Rule{ID: "archive"})
	if configuration.Empty() {
		t.Error("configuration with a rule reported as empty")
	}
	out, err := json.Marshal(Filter{Tag: Tag{Key: "team", Value: "storage"}})
	if err != nil || string(out) != `{"Tag":{"Key":"team","Value":"storage"}}` {
		t.Errorf("single-tag filter = %s, error = %v", out, err)
	}
}

func TestLifecycleTransitionsValidateStorageClassAndInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action json.Unmarshaler
	}{
		{"current", &Transition{}},
		{"noncurrent", &NoncurrentVersionTransition{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.action.UnmarshalJSON([]byte(`{"Days":1}`)); !errors.Is(err, errMissingStorageClass) {
				t.Errorf("missing storage class error = %v", err)
			}
			if err := tc.action.UnmarshalJSON([]byte(`{"StorageClass":`)); err == nil {
				t.Error("invalid transition JSON accepted")
			}
		})
	}
}

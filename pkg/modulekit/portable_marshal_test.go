package modulekit_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sannados/sannad/pkg/modulekit"
)

// halfEncoder has hidden state and can marshal itself but not decode: it
// would leave the process and fail to arrive.
type halfEncoder struct{ secret string }

func (h halfEncoder) MarshalJSON() ([]byte, error) { return json.Marshal(h.secret) }

// fullEncoder has hidden state and encodes itself both ways.
type fullEncoder struct{ secret string }

func (f fullEncoder) MarshalJSON() ([]byte, error) { return json.Marshal(f.secret) }
func (f *fullEncoder) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &f.secret)
}

// TestTypesThatEncodeThemselvesArePortable: a contract carrying a time, or any
// type with its own two-way encoding, is portable; its hidden state travels
// in that encoding. Negative control: remove the encodesItself check in
// checkPortable and the time case is refused ("At.wall is unexported").
func TestTypesThatEncodeThemselvesArePortable(t *testing.T) {
	type dated struct {
		At    time.Time  `json:"at"`
		Until *time.Time `json:"until"`
	}
	for _, v := range []any{dated{}, struct{ F fullEncoder }{}, []time.Time{}} {
		if err := modulekit.AssertPortable(v); err != nil {
			t.Errorf("%T: %v", v, err)
		}
	}
	if err := modulekit.AssertPortable(struct{ H halfEncoder }{}); !errors.Is(err, modulekit.ErrNotPortable) {
		t.Errorf("a type that can only marshal must stay refused: %v", err)
	}
}

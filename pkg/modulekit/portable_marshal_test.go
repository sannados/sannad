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

// ptrJSONEncoder marshals only through a pointer: encoding/json skips that
// marshaler for a non-addressable value and writes {}.
type ptrJSONEncoder struct{ secret string }

func (p *ptrJSONEncoder) MarshalJSON() ([]byte, error) { return json.Marshal(p.secret) }
func (p *ptrJSONEncoder) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &p.secret) }

// ptrTextEncoder is the same with the text pair.
type ptrTextEncoder struct{ secret string }

func (p *ptrTextEncoder) MarshalText() ([]byte, error) { return []byte(p.secret), nil }
func (p *ptrTextEncoder) UnmarshalText(b []byte) error { p.secret = string(b); return nil }

// TestPointerReceiverMarshalersAreRefused: a marshaler on the pointer type is
// not called when a result is marshaled by value, so the hidden state would be
// lost silently. Negative control: accept ptr.Implements for the marshal half
// and both cases pass AssertPortable while json.Marshal writes {}.
func TestPointerReceiverMarshalersAreRefused(t *testing.T) {
	for _, v := range []any{struct{ F ptrJSONEncoder }{}, struct{ G ptrTextEncoder }{}} {
		if err := modulekit.AssertPortable(v); !errors.Is(err, modulekit.ErrNotPortable) {
			t.Errorf("%T: want refusal, got %v", v, err)
		}
	}
}

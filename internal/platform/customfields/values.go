package customfields

import (
	"encoding/json"
	"fmt"

	"github.com/sannados/sannad/internal/kernel/settingschema"
	"github.com/sannados/sannad/pkg/modulekit"
)

// MaxBlobBytes bounds the stored extensions of one entity, hidden values
// included (ADR 0010 §3).
const MaxBlobBytes = 16 * 1024

// defSet is one tenant's definitions for one (module, entity type), by key.
type defSet map[string]def

func (ds defSet) live(key string) (def, bool) {
	d, ok := ds[key]
	return d, ok && d.State == modulekit.FieldLive
}

// hidden reports whether key's value is a hidden value: the field is deleted
// or being purged.
func (ds defSet) hidden(key string) bool {
	d, ok := ds[key]
	return ok && d.State != modulekit.FieldLive
}

// checkValues validates every key of next as a live field. Problems name the
// key and the rule, never the value: custom fields may hold personal data,
// and an error message travels to logs and responses.
func (ds defSet) checkValues(next map[string]json.RawMessage, problems map[string]string) {
	for key, raw := range next {
		d, ok := ds[key]
		switch {
		case !ok:
			problems[key] = "not a field of this entity type"
		case d.State != modulekit.FieldLive:
			problems[key] = "the field is deleted; its key cannot be written"
		default:
			if _, err := settingschema.DecodeField(d.settingDef(), raw); err != nil {
				problems[key] = fmt.Sprintf("does not satisfy its definition (type %s and its constraints)", d.Type)
			}
		}
	}
}

func checkSize(blob modulekit.Extensions, problems map[string]string) {
	if len(blob) > MaxBlobBytes {
		problems["(extensions)"] = fmt.Sprintf("stored custom fields exceed %d bytes, hidden values included; purge deleted fields to free space", MaxBlobBytes)
	}
}

func parse(blob modulekit.Extensions) (map[string]json.RawMessage, error) {
	m, err := blob.Map()
	if err != nil {
		return nil, &ValueError{Problems: map[string]string{"(extensions)": "not a JSON object"}}
	}
	for k, v := range m {
		if string(v) == "null" {
			delete(m, k)
		}
	}
	return m, nil
}

// validateCreate checks a new entity's extensions.
func (ds defSet) validateCreate(next modulekit.Extensions) error {
	values, err := parse(next)
	if err != nil {
		return err
	}
	problems := map[string]string{}
	ds.checkValues(values, problems)
	for key, d := range ds {
		if d.State == modulekit.FieldLive && d.Required {
			if _, ok := values[key]; !ok {
				problems[key] = "required"
			}
		}
	}
	checkSize(modulekit.FromMap(values), problems)
	if len(problems) > 0 {
		return &ValueError{Problems: problems}
	}
	return nil
}

// merge checks next as a write replacing stored and returns next with
// stored's hidden values carried forward. A required field the stored row has
// cannot be cleared; a row that never had it may still be written without it.
// Keys in stored with no definition at all are dropped: no field owns them.
func (ds defSet) merge(stored, next modulekit.Extensions) (modulekit.Extensions, error) {
	old, err := parse(stored)
	if err != nil {
		return "", err
	}
	values, err := parse(next)
	if err != nil {
		return "", err
	}
	problems := map[string]string{}
	ds.checkValues(values, problems)
	for key, d := range ds {
		if d.State != modulekit.FieldLive || !d.Required {
			continue
		}
		if _, had := old[key]; had {
			if _, has := values[key]; !has {
				problems[key] = "required; it cannot be cleared"
			}
		}
	}
	for key, raw := range old {
		if ds.hidden(key) {
			values[key] = raw
		}
	}
	merged := modulekit.FromMap(values)
	checkSize(merged, problems)
	if len(problems) > 0 {
		return "", &ValueError{Problems: problems}
	}
	return merged, nil
}

// erasePersonal removes every personal-data field, live and hidden, and every
// key no definition owns: an unowned value's nature is unknown, and keeping
// it is the unsafe guess.
func (ds defSet) erasePersonal(stored modulekit.Extensions) (modulekit.Extensions, error) {
	values, err := parse(stored)
	if err != nil {
		return "", err
	}
	for key := range values {
		if d, ok := ds[key]; !ok || d.PersonalData {
			delete(values, key)
		}
	}
	return modulekit.FromMap(values), nil
}

// filter keeps live fields only: what an ordinary read returns.
func (ds defSet) filter(stored modulekit.Extensions) (modulekit.Extensions, error) {
	values, err := parse(stored)
	if err != nil {
		return "", err
	}
	for key := range values {
		if _, ok := ds.live(key); !ok {
			delete(values, key)
		}
	}
	return modulekit.FromMap(values), nil
}

// filterEvent keeps live fields that may appear in events.
func (ds defSet) filterEvent(stored modulekit.Extensions) (modulekit.Extensions, error) {
	values, err := parse(stored)
	if err != nil {
		return modulekit.NoExtensions, nil
	}
	for key := range values {
		if d, ok := ds.live(key); !ok || !d.InEvents {
			delete(values, key)
		}
	}
	return modulekit.FromMap(values), nil
}

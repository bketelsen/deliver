package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// DiscoveryVersion is the version of the discovery result format that this
// code reads and writes.
const DiscoveryVersion = 1

// MaxFindings is the largest number of findings that one discovery result may
// ask for and hold.
const MaxFindings = 20

// The status of a discovery. Only a complete discovery with no findings means
// that the investigation found nothing.
const (
	DiscoveryComplete   = "complete"
	DiscoveryIncomplete = "incomplete"
)

// Discovery is the result of one read-only investigation of one repository at
// one commit. The format is in docs/specs/discovery-result.md.
type Discovery struct {
	Version  int       `json:"version"`
	Repo     string    `json:"repo"`
	Revision string    `json:"revision"`
	Focus    string    `json:"focus"`
	Status   string    `json:"status"`
	Failure  string    `json:"failure,omitempty"`
	Limit    int       `json:"limit"`
	Specs    int       `json:"specs"`
	Findings []Finding `json:"findings"`
}

// Finding is one problem that a discovery found. Its place in Findings is its
// rank: the first is the most important.
type Finding struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Evidence  []string `json:"evidence"`
	Rationale string   `json:"rationale"`
	Spec      *Spec    `json:"spec,omitempty"`
}

var (
	findingKey = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	revision   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

const maxKeyLength = 64

// ParseDiscovery reads one discovery result. It refuses unknown fields, field
// names in another case, repeated fields, a missing or null specs, a null
// failure or finding spec, trailing data and every result that Validate
// refuses. Decoding and the checks of names stop at the first error; only
// Validate reports every problem it finds.
func ParseDiscovery(data []byte) (*Discovery, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var d Discovery
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("invalid discovery result: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid discovery result: data after the JSON object")
	}
	// encoding/json matches field names without regard to case and lets the
	// last of two equal names win. Readers in other languages do not, so
	// check the exact names, and that none repeats, before trusting d.
	if err := checkMembers(json.NewDecoder(bytes.NewReader(data)), reflect.TypeFor[Discovery](), "the result"); err != nil {
		return nil, fmt.Errorf("invalid discovery result: %w", err)
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return &d, nil
}

// Validate reports every rule violation of a decoded discovery result in one
// error.
func (d Discovery) Validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if d.Version != DiscoveryVersion {
		add("version must be %d, not %d", DiscoveryVersion, d.Version)
	}
	if !oneLine(d.Repo) {
		add("repo must be one line of text")
	}
	if !revision.MatchString(d.Revision) {
		add("revision must be a full commit hash in lowercase hexadecimal")
	}
	if !oneLine(d.Focus) {
		add("focus must be one line of text")
	}
	switch d.Status {
	case DiscoveryComplete:
		if d.Failure != "" {
			add("failure must be empty when status is %q", DiscoveryComplete)
		}
	case DiscoveryIncomplete:
		if strings.TrimSpace(d.Failure) == "" {
			add("failure must say why the investigation is incomplete")
		}
	default:
		add("status must be %q or %q", DiscoveryComplete, DiscoveryIncomplete)
	}
	if d.Limit < 1 || d.Limit > MaxFindings {
		add("limit must be from 1 to %d", MaxFindings)
	}
	if d.Specs < 0 || d.Specs > d.Limit {
		add("specs must be from 0 to limit")
	}
	if d.Findings == nil {
		add("findings is required; use [] for none")
	}
	if len(d.Findings) > d.Limit {
		add("findings has %d entries, more than the limit of %d", len(d.Findings), d.Limit)
	}

	seen := map[string]int{}
	for i, f := range d.Findings {
		name := fmt.Sprintf("finding %d", i+1)
		if !findingKey.MatchString(f.Key) || len(f.Key) > maxKeyLength {
			add("%s: key must be lowercase letters and digits in words joined by -, at most %d characters", name, maxKeyLength)
		} else {
			name = fmt.Sprintf("finding %d (%s)", i+1, f.Key)
			if first, ok := seen[f.Key]; ok {
				add("%s: key is the same as that of finding %d", name, first)
			} else {
				seen[f.Key] = i + 1
			}
		}
		if !oneLine(f.Title) {
			add("%s: title must be one line of text", name)
		}
		if len(f.Evidence) == 0 || slices.ContainsFunc(f.Evidence, func(e string) bool { return strings.TrimSpace(e) == "" }) {
			add("%s: evidence must list at least one statement, and none may be empty", name)
		}
		if strings.TrimSpace(f.Rationale) == "" {
			add("%s: rationale must not be empty", name)
		}
		switch {
		case f.Spec != nil:
			if err := f.Spec.validate(); err != nil {
				add("%s: %s", name, err)
			}
		case i < d.Specs:
			add("%s: spec is required, because specs is %d", name, d.Specs)
		}
	}

	if problems != nil {
		return fmt.Errorf("invalid discovery result: %s", strings.Join(problems, "; "))
	}
	return nil
}

// requiredMembers names, for each type, the fields that must be present and
// not null, because their zero value is valid and would hide their absence.
var requiredMembers = map[reflect.Type][]string{
	reflect.TypeFor[Discovery](): {"specs"},
}

// optionalMembers names, for each type, the fields that may be absent but
// must not be null when present. encoding/json decodes null as absent, and
// writing the result back drops it, while the format names a string or an
// object for them.
var optionalMembers = map[reflect.Type][]string{
	reflect.TypeFor[Discovery](): {"failure"},
	reflect.TypeFor[Finding]():   {"spec"},
}

// checkMembers reads one JSON value of type t from dec, which holds valid JSON
// that already decoded into t. It refuses an object member whose name is not
// exactly the json name of a field, a member that repeats, a required member
// that is missing or null, and an optional member that is null. A nil t
// accepts any value.
func checkMembers(dec *json.Decoder, t reflect.Type, where string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	return checkToken(dec, tok, t, where)
}

// checkToken is checkMembers for a value whose first token was read already.
func checkToken(dec *json.Decoder, tok json.Token, t reflect.Type, where string) error {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if delim == '[' {
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for i := 1; dec.More(); i++ {
			if err := checkMembers(dec, elem, fmt.Sprintf("%s, item %d", where, i)); err != nil {
				return err
			}
		}
		_, err := dec.Token() // ]
		return err
	}

	// An object. Only a struct has a fixed set of names.
	var fields map[string]reflect.Type
	if t != nil && t.Kind() == reflect.Struct {
		fields = map[string]reflect.Type{}
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.IsExported() && name != "-" && name != "" {
				fields[name] = f.Type
			}
		}
	}
	required := requiredMembers[t]
	optional := optionalMembers[t]
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := tok.(string)
		ft, known := fields[name]
		if fields != nil && !known {
			return fmt.Errorf("%s: unknown field %q (names are case sensitive)", where, name)
		}
		if seen[name] {
			return fmt.Errorf("%s: field %q appears more than once", where, name)
		}
		seen[name] = true
		if tok, err = dec.Token(); err != nil {
			return err
		}
		if tok == nil && (slices.Contains(required, name) || slices.Contains(optional, name)) {
			return fmt.Errorf("%s: field %q must not be null", where, name)
		}
		if err := checkToken(dec, tok, ft, fmt.Sprintf("%s, field %q", where, name)); err != nil {
			return err
		}
	}
	for _, name := range required {
		if !seen[name] {
			return fmt.Errorf("%s: field %q is required", where, name)
		}
	}
	_, err := dec.Token() // }
	return err
}

func oneLine(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "\r\n")
}

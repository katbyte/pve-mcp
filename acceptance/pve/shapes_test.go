//go:build acceptance

package pve_test

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// declared is the JSON names a record's fields are read from, its embedded records' included, and net[n] for a field of net0, net1 and the rest.
func declared(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	out := []string{}
	for f := range t.Fields() {
		if f.Anonymous {
			out = append(out, declared(f.Type)...)

			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-" && f.Type.Kind() == reflect.Map && f.Type.Key().Kind() == reflect.Int && strings.HasSuffix(f.Name, "N"):
			// a run of numbered keys, NetN for net0, net1 and the rest
			out = append(out, strings.ToLower(strings.TrimSuffix(f.Name, "N"))+"[n]")
		case name != "" && name != "-":
			out = append(out, name)
		}
	}

	return out
}

// sent is the names PVE wrote in an answer's data, a record or each of a list of them, sorted.
func sent(t *testing.T, body []byte) []string {
	t.Helper()

	var wrapped struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		t.Fatalf("the answer is not PVE's {\"data\": ...}: %v: %s", err, body)
	}

	var records []map[string]json.RawMessage
	if json.Unmarshal(wrapped.Data, &records) != nil {
		var one map[string]json.RawMessage
		if err := json.Unmarshal(wrapped.Data, &one); err != nil {
			return nil
		}
		records = []map[string]json.RawMessage{one}
	}

	out := []string{}
	for _, r := range records {
		for name := range r {
			out = append(out, name)
		}
	}
	slices.Sort(out)

	return slices.Compact(out)
}

// raw is what a call answers as PVE wrote it, asked for with root's token outside the client: for what the client cannot be asked.
func raw(t *testing.T, method, path string) (status int, body []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, live.c.Client.BaseURL+"/api2/json"+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "PVEAPIToken="+live.token)
	res, err := live.c.Client.HTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()

	if body, err = io.ReadAll(res.Body); err != nil {
		t.Fatal(err)
	}

	return res.StatusCode, body
}

// fits checks that what PVE answered for a call reads into the record the client has for it, and reports every name it wrote that the record leaves
// out, beside those a test expects: what is left out is dropped without a word.
func fits(t *testing.T, path string, record any, expected ...string) {
	t.Helper()

	status, body := raw(t, http.MethodGet, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, status, body)
	}

	var wrapped struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		t.Fatal(err)
	}
	into := reflect.New(reflect.TypeOf(record))
	if err := json.Unmarshal(wrapped.Data, into.Interface()); err != nil {
		t.Errorf("GET %s does not read into %T: %v\n%s", path, record, err, wrapped.Data)
	}

	known := declared(reflect.TypeOf(record))
	missing := []string{}
	for _, name := range sent(t, body) {
		if !slices.Contains(known, name) && !slices.Contains(known, strings.TrimRight(name, "0123456789")+"[n]") && !slices.Contains(expected, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("GET %s writes %s, which %T leaves out", path, strings.Join(missing, ", "), record)
	}
}

package pve

import (
	"context"
	"reflect"
	"testing"
)

// Every method gives back the error of a request it cannot build, and the result of each says it has no answer to make a record of. These are the
// paths no server can lead a method down, so the generated tests never take them.
func TestEveryMethodGivesBackTheErrorOfARequestItCannotBuild(t *testing.T) {
	t.Parallel()

	c, _ := newOperationServer(t, 200, "", "")
	c.Client.BaseURL = "http://pve.example.net\x7f"

	v := reflect.ValueOf(*c)
	contextType, errorType := reflect.TypeFor[context.Context](), reflect.TypeFor[error]()
	called, records := 0, 0
	for i := range v.NumMethod() {
		m := v.Type().Method(i)
		mt := m.Type
		if mt.NumIn() < 2 || mt.In(1) != contextType || mt.NumOut() != 2 || mt.Out(1) != errorType {
			continue
		}

		// the path's parts and a request as nothing, with no options
		args := []reflect.Value{reflect.ValueOf(t.Context())}
		for j := 2; j < mt.NumIn(); j++ {
			if mt.IsVariadic() && j == mt.NumIn()-1 {
				break
			}
			args = append(args, reflect.Zero(mt.In(j)))
		}
		out := v.Method(i).Call(args)
		called++
		if out[1].IsNil() {
			t.Errorf("%s sent a request it could not build", m.Name)
		}

		if record := out[0].MethodByName("Record"); record.IsValid() {
			records++
			if got := record.Call(nil); got[1].IsNil() {
				t.Errorf("%s's Record made a record of no answer", m.Name)
			}
		}
	}

	// a method that stopped taking a context first would drop out unseen, so a count far below the API's says the walk is broken
	if called < 600 || records < 100 {
		t.Errorf("walked %d methods and %d records: fewer than the API has", called, records)
	}
}

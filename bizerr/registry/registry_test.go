package registry

import "testing"

func TestRegistry(t *testing.T) {
	m, e := Parse(Services)
	if e != nil {
		t.Fatal(e)
	}
	if m["wgwardrobe"] != 11 || m["wgusercenter"] != 12 || m["wgusermemory"] != 13 {
		t.Fatal("existing service ranges changed")
	}
	for _, raw := range []string{"[]", "null", `[{"service":"a","prefix":10},{"service":"b","prefix":10}]`, `[{"service":"a","prefix":10},{"service":"A","prefix":11}]`, `[{"service":"a","prefix":9}]`, `[{"service":"a","prefix":100}]`, `[{"service":"a","prefix":15}]{}`} {
		if _, e := Parse([]byte(raw)); e == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, bad := range []map[string]int{{}, {"a": 12}} {
		if CheckUpdate(map[string]int{"a": 10}, bad) == nil {
			t.Fatal("removed or reassigned prefix")
		}
	}
}

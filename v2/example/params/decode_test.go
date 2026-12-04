package params

import (
	"encoding/json"
	"encoding/xml"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestDecodeTrims: a type with no required property still trims.
func TestDecodeTrims(t *testing.T) {
	var n Note
	if err := json.Unmarshal([]byte(`{"text":"  a b  "}`), &n); err != nil || n.Text != "a b" {
		t.Errorf("got %q, %v", n.Text, err)
	}
}

// TestLabelBounds: the bounds of a string hold on values that are not plain
// strings: a pointer, a uuid, base64 bytes and the items of a list.
func TestLabelBounds(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{"required pointer", `{"code":"ab"}`, true},
		{"required pointer missing", `{}`, false},
		{"required pointer null", `{"code":null}`, false},
		{"required pointer short", `{"code":"a"}`, false},
		{"required pointer empty", `{"code":""}`, false},
		{"optional pointer empty", `{"code":"ab","note":""}`, false},
		{"optional pointer zero", `{"code":"ab","weight":0}`, false},
		{"uuid", `{"code":"ab","id":"0b9f6f2e-5a6c-4d8e-9a43-2f1d6c7b8a90"}`, true},
		{"bytes of 8 characters", `{"code":"ab","stamp":"YWJjZA=="}`, true},
		{"bytes of 4 characters", `{"code":"ab","stamp":"YWJj"}`, false},
		{"bytes of 12 characters", `{"code":"ab","stamp":"YWJjZGVmZ2hp"}`, true},
		{"bytes of 16 characters", `{"code":"ab","stamp":"YWJjZGVmZ2hpams="}`, false},
		{"item too long", `{"code":"ab","mails":["a@b.c","ab@cd.e"]}`, false},
		{"item an email", `{"code":"ab","mails":["a@b.c"]}`, true},
		{"item not an email", `{"code":"ab","mails":["a.b"]}`, false},
		{"item in angle brackets", `{"code":"ab","mails":["<a@b>"]}`, false},
		{"maxLength 0", `{"code":"ab","none":"a"}`, false},
		{"pointer trimmed", `{"code":"ab","tag":"  abc  "}`, true},
		{"nullable enum null", `{"code":"ab","shade":null}`, true},
		{"nullable enum off", `{"code":"ab","shade":"pink"}`, false},
		{"enum null", `{"code":"ab","fit":null}`, false},
	}

	for _, tt := range tests {
		var l Label
		err := json.Unmarshal([]byte(tt.body), &l)
		if err == nil {
			err = l.Validate()
		}

		if (err == nil) != tt.ok {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}
}

// TestLoanShared: a type of another file takes the Go type and the rules
// of the component it means: the time of the file is the time.Time of
// Time, and its code is ShelfCode, a $ref to the same place.
func TestLoanShared(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{"valid", `{"due":"2026-12-04T10:00:00Z","code":"ab"}`, true},
		{"short code", `{"due":"2026-12-04T10:00:00Z","code":"a"}`, false},
		{"not a time", `{"due":"soon","code":"ab"}`, false},
	}

	for _, tt := range tests {
		var l Loan
		err := json.Unmarshal([]byte(tt.body), &l)
		if err == nil {
			err = l.Validate()
		}

		if (err == nil) != tt.ok {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}

	var l Loan
	var _ time.Time = l.Due
	var _ ShelfCode = l.Code
}

// TestLabelXML: a required pointer is read from xml too.
func TestLabelXML(t *testing.T) {
	var l Label
	if err := xml.Unmarshal([]byte(`<label><code>ab</code></label>`), &l); err != nil || l.Code == nil || *l.Code != "ab" {
		t.Errorf("got %v, %v", l.Code, err)
	}

	if err := xml.Unmarshal([]byte(`<label></label>`), &l); err == nil {
		t.Error("a missing code passed")
	}
}

// TestSlotNull: a required property that may be null takes null, but its
// key must come. A pointer keeps null as nil. An enum goes out as null
// again, as "" is not one of its values.
func TestSlotNull(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{"null", `{"place":null,"mark":null,"side":null}`, true},
		{"values", `{"place":"a","mark":"b","side":"left"}`, true},
		{"missing", `{"mark":"b","side":null}`, false},
		{"pointer missing", `{"place":"a","side":null}`, false},
		{"enum missing", `{"place":"a","mark":null}`, false},
		{"enum empty", `{"place":"a","mark":null,"side":""}`, false},
		{"nested key", `{"x":{"place":"a"},"mark":null,"side":null}`, false},
		{"null body", `null`, false},
	}

	for _, tt := range tests {
		var s Slot
		err := json.Unmarshal([]byte(tt.body), &s)
		if (err == nil) != tt.ok {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}

	var s Slot
	if err := json.Unmarshal([]byte(`{"place":"a","mark":null,"side":null}`), &s); err != nil || s.Mark != nil || s.Place != "a" {
		t.Errorf("got %q, %v, %v", s.Place, s.Mark, err)
	}

	if out, err := json.Marshal(s); err != nil || string(out) != `{"mark":null,"place":"a","side":null}` {
		t.Errorf("out %s, %v", out, err)
	}

	// The error of a wrong type names the property.
	if err := json.Unmarshal([]byte(`{"place":5,"mark":null,"side":null}`), &s); err == nil || !strings.Contains(err.Error(), "place") {
		t.Errorf("got %v", err)
	}
}

// TestRackEmpty: a nil required list, map or bytes goes out empty, as
// null is not a value of it. A nullable one keeps null, an optional one
// stays out.
func TestRackEmpty(t *testing.T) {
	out, err := json.Marshal(Rack{})
	if err != nil || string(out) != `{"blob":"","notes":null,"sizes":{},"tags":[]}` {
		t.Errorf("got %s, %v", out, err)
	}

	out, err = json.Marshal(Rack{Tags: []string{"a"}})
	if err != nil || !strings.Contains(string(out), `"tags":["a"]`) {
		t.Errorf("got %s, %v", out, err)
	}
}

// TestEmptyListDefault: a list property with the default [] is an empty
// list, not nil, when the body leaves it out.
func TestEmptyListDefault(t *testing.T) {
	var c Copy
	if err := json.Unmarshal([]byte(`{"copies":1}`), &c); err != nil || c.Stamps == nil || len(c.Stamps) != 0 {
		t.Errorf("json: got %#v, %v", c.Stamps, err)
	}

	c = Copy{}
	if err := xml.Unmarshal([]byte(`<copy><copies>1</copies></copy>`), &c); err != nil || c.Stamps == nil || len(c.Stamps) != 0 {
		t.Errorf("xml: got %#v, %v", c.Stamps, err)
	}
}

// TestPackAllOf: an allOf of a $ref and an object in place has the
// properties and the rules of both parts, and the served spec keeps the
// allOf.
func TestPackAllOf(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{"both parts", `{"text":"a","count":3}`, true},
		{"first part missing", `{"count":3}`, false},
		{"second part missing", `{"text":"a"}`, false},
		{"rule of second part", `{"text":"a","count":11}`, false},
		{"rule of a $ref with words", `{"text":"a","count":3,"short":"abcd"}`, false},
		{"rule of an item that is a $ref with words", `{"text":"a","count":3,"shorts":["abc","abcd"]}`, false},
		{"rule of a type under another name", `{"text":"a","count":3,"copy":{}}`, false},
		{"all rules kept", `{"text":"a","count":3,"short":"abc","shorts":["abc"],"copy":{"text":"b"}}`, true},
		{"maxProperties of a part", `{"text":"a","count":3,"short":"abc","shorts":["abc"],"copy":{"text":"b"},"more":1}`, false},
	}

	for _, tt := range tests {
		var p Pack
		err := json.Unmarshal([]byte(tt.body), &p)
		if err == nil {
			err = p.Validate()
		}

		if (err == nil) != tt.ok {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}

	rec := httptest.NewRecorder()
	Spec(rec, httptest.NewRequest("GET", "/spec", nil))
	if !strings.Contains(rec.Body.String(), `"Pack":{"allOf":[`) {
		t.Error("the served spec lost the allOf of Pack")
	}
}

// TestAllOfReadOnly: a property that one part of an allOf marks readOnly
// is readOnly in the merged type, whichever part comes first, so a request
// may leave it off.
func TestAllOfReadOnly(t *testing.T) {
	for name, v := range map[string]interface {
		json.Unmarshaler
		Validate() error
	}{"stamp first": &StampedTag{}, "stamp last": &TagStamped{}, "mark only": &MarkedTag{}} {
		err := v.UnmarshalJSON([]byte(`{"name":"x"}`))
		if err == nil {
			err = v.Validate()
		}

		if err != nil {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// TestAllOfRequired: a part may require a property of another part.
func TestAllOfRequired(t *testing.T) {
	var v NamedTag
	err := v.UnmarshalJSON([]byte(`{"id":"x"}`))
	if err == nil {
		err = v.Validate()
	}

	if err == nil {
		t.Error("a NamedTag without name passed")
	}
}

// TestCardReadOnly: a request may leave a required readOnly property off,
// its rules still hold when it is sent, and a response always has it.
func TestCardReadOnly(t *testing.T) {
	tests := []struct {
		name string
		body string
		ok   bool
	}{
		{"no id", `{"title":"a"}`, true},
		{"id", `{"id":"abc","title":"a"}`, true},
		{"short id", `{"id":"ab","title":"a"}`, false},
		{"no title", `{"id":"abc"}`, false},
	}

	for _, tt := range tests {
		var c Card
		err := json.Unmarshal([]byte(tt.body), &c)
		if err == nil {
			err = c.Validate()
		}

		if (err == nil) != tt.ok {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}

	if out, err := json.Marshal(Card{Title: "a"}); err != nil || string(out) != `{"id":"","title":"a"}` {
		t.Errorf("got %s, %v", out, err)
	}
}

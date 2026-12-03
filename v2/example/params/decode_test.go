package params

import (
	"encoding/json"
	"encoding/xml"
	"testing"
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

package main

import (
	"errors"
	"io"
	"testing"
)

// An answer for somebody else fails the client whatever else is right about it.
func TestJudge(t *testing.T) {
	for _, c := range []struct {
		name, check, subject, area string
		rows                       [][]string
		err                        error
		ok, wrong                  bool
	}{
		{"mine", "me", "a", "", [][]string{{"a"}}, nil, true, false},
		{"another's", "me", "a", "", [][]string{{"b"}}, nil, false, true},
		{"one row of another's", "me", "a", "", [][]string{{"a"}, {"b"}}, nil, false, true},
		{"my area", "area", "a", "eu", [][]string{{"a", "eu"}}, nil, true, false},
		{"another area under my name", "area", "a", "eu", [][]string{{"a", "eu"}, {"a", "us"}}, nil, false, true},
		{"nothing", "me", "a", "", nil, nil, false, false},
		{"no subject to compare", "me", "", "", [][]string{{""}}, nil, false, false},
		{"refused", "!sales", "a", "", nil, errors.New(`no "sales"`), true, false},
		{"not refused", "!sales", "a", "", [][]string{{"a"}}, nil, false, true},
		{"another error", "!sales", "a", "", nil, errors.New("timeout"), false, false},
		{"an error", "me", "a", "", nil, errors.New("timeout"), false, false},
	} {
		if ok, wrong, detail := Judge(c.check, c.subject, c.area, c.rows, c.err); ok != c.ok || wrong != c.wrong {
			t.Errorf("%s: ok %v wrong %v (%s)", c.name, ok, wrong, detail)
		}
	}
}

func TestReport(t *testing.T) {
	if report(io.Discard, nil) {
		t.Error("a run of no statement passed")
	}
	if report(io.Discard, map[string]*tally{"a": {ok: 9, fail: 1, wrong: 1}}) {
		t.Error("a wrong answer passed")
	}
	if !report(io.Discard, map[string]*tally{"a": {ok: 9}}) {
		t.Error("a good run failed")
	}
}

func TestSubject(t *testing.T) {
	if got := Subject("e30.eyJzdWIiOiJ1LTEifQ.x"); got != "u-1" {
		t.Errorf("%q", got)
	}
	if got := Subject("nonsense"); got != "" {
		t.Errorf("%q", got)
	}
}

package main

import (
	"testing"
	"time"
)

func TestFill(t *testing.T) {
	if got := Fill("CREATE VIRTUAL TABLE dyn{i}.orders AS dynsrc{i}.public.orders", 12); got !=
		"CREATE VIRTUAL TABLE dyn12.orders AS dynsrc12.public.orders" {
		t.Fatalf("filled %q", got)
	}
}

// a sequence of outcomes, one per try
func seq(outcomes ...string) func() string {
	i := 0
	return func() string {
		o := outcomes[min(i, len(outcomes)-1)]
		i++
		return o
	}
}

func TestAwaitInRow(t *testing.T) {
	tries := map[string]int{}
	// a node behind answers "not yet" between two answers: the row starts again
	first, all, ok := Await(seq(tryNotYet, tryAnswered, tryNotYet, tryAnswered, tryAnswered, tryAnswered),
		tryAnswered, 3, time.Second, 0, tries)
	if !ok || first == 0 || all < first {
		t.Fatalf("first %v, all %v, ok %v", first, all, ok)
	}
	if tries[tryAnswered] != 4 || tries[tryNotYet] != 2 {
		t.Fatalf("tries counted %v", tries)
	}
}

func TestAwaitDeadline(t *testing.T) {
	tries := map[string]int{}
	first, all, ok := Await(seq(tryReadable), tryRefused, 2, 30*time.Millisecond, 5*time.Millisecond, tries)
	if ok || first != 0 || all != 0 {
		t.Fatalf("a row never reached: first %v, all %v, ok %v", first, all, ok)
	}
	if tries[tryReadable] == 0 || tries[tryRefused] != 0 {
		t.Fatalf("tries counted %v", tries)
	}
}

func TestAwaitOneTry(t *testing.T) {
	// a row of 0 or 1 is one success
	for _, row := range []int{0, 1} {
		tries := map[string]int{}
		if _, _, ok := Await(seq(tryAnswered), tryAnswered, row, time.Second, 0, tries); !ok || tries[tryAnswered] != 1 {
			t.Fatalf("row %d: ok %v, tries %v", row, ok, tries)
		}
	}
}

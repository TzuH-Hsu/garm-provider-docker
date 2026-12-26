package main

import "testing"

func TestCompressed(t *testing.T) {
	if n, err := compressed("dependency cache"); err != nil || n == 0 {
		t.Fatalf("compressed = %d, %v", n, err)
	}
}

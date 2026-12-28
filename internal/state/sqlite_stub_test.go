//go:build !sqlite

package state

import "testing"

func TestSQLiteOpenUnsupportedWithoutBuildTag(t *testing.T) {
	if _, err := OpenSQLite("state.sqlite"); err == nil {
		t.Fatal("OpenSQLite should fail in builds without the sqlite tag")
	}
}

package database

import (
	"path/filepath"
	"testing"
)

func TestWriterPragmasSurviveConnectionReplacement(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "orva.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	check := func(t *testing.T) {
		t.Helper()
		conn, err := db.write.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, p := range []struct {
			name string
			want int
		}{
			{"wal_autocheckpoint", 10000},
			{"journal_size_limit", 67108864},
			{"synchronous", 1},
		} {
			var got int
			if err := conn.QueryRowContext(t.Context(), "PRAGMA "+p.name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != p.want {
				t.Errorf("%s = %d, want %d", p.name, got, p.want)
			}
		}
	}

	t.Run("initial", check)
	before := db.write.Stats().MaxIdleClosed
	db.write.SetMaxIdleConns(0)
	if db.write.Stats().MaxIdleClosed <= before {
		t.Fatal("test did not retire the initial connection")
	}
	db.write.SetMaxIdleConns(1)
	t.Run("replacement", check)
}

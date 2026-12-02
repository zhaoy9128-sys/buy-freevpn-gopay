package main

import (
	"database/sql"
	"time"
)

func adminTime(value any) string {
	var t time.Time
	switch v := value.(type) {
	case time.Time:
		t = v
	case sql.NullTime:
		if v.Valid {
			t = v.Time
		}
	}
	if t.IsZero() {
		return "—"
	}
	return t.In(time.FixedZone("CST", 8*60*60)).Format("2006-01-02 15:04:05")
}

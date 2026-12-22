package handlers

import (
	"testing"
	"time"
)

func TestParseReadings(t *testing.T) {
	list, err := parseReadings("meter;at;value\r\nHALL-1;2026-12-22 22:00;34,5\r\n\r\nHALL-2;2026-12-22T21:15:00Z;7\r\n")
	if err != nil || len(list) != 2 || list[0].Meter != "HALL-1" || list[0].Value != 34.5 || list[1].Value != 7 {
		t.Fatalf("%+v %v", list, err)
	}
	if want := time.Date(2026, 12, 22, 22, 0, 0, 0, time.Local); !list[0].At.Equal(want) || !list[1].At.Equal(time.Date(2026, 12, 22, 21, 15, 0, 0, time.UTC)) {
		t.Errorf("times: %v %v", list[0].At, list[1].At)
	}
	for _, text := range []string{"", "meter,at,value", "H,2026-12-22 22:00", "H,22.12.2026,5", "H,2026-12-22 22:00,x", "\"H,2026"} {
		if list, err := parseReadings(text); err == nil {
			t.Errorf("%q was accepted: %v", text, list)
		}
	}
}

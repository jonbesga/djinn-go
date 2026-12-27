package orm

import (
	"encoding/json"
	"time"
)

// Date is a calendar day with no time or time zone.
type Date struct{ t time.Time }

// NewDate returns the given day.
func NewDate(year int, month time.Month, day int) Date {
	return Date{time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

// DateOf returns the day t falls on in its own time zone.
func DateOf(t time.Time) Date { return NewDate(t.Date()) }

// Time returns midnight UTC on the day.
func (d Date) Time() time.Time { return d.t }

// DateOnly tells templates to show the day without converting time zones.
func (d Date) DateOnly() time.Time { return d.t }

func (d Date) IsZero() bool                 { return d.t.IsZero() }
func (d Date) String() string               { return d.t.Format("2006-01-02") }
func (d Date) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

func (d *Date) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t, err := time.Parse("2006-01-02", s)
	d.t = t
	return err
}

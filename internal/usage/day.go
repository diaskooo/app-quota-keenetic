package usage

import "time"

// Day returns the local calendar day containing t: its date (YYYY-MM-DD) and minute bounds [start, end).
// Days are calendar days in the router's zone, so DST days are 23 or 25 hours long.
func Day(t time.Time, loc *time.Location) (date string, start, end Minute) {
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)
	s := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	e := s.AddDate(0, 0, 1)
	return s.Format("2006-01-02"), Minute(s.Unix() / 60), Minute(e.Unix() / 60)
}

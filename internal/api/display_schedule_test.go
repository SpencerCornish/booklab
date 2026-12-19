package api

import (
	"strings"
	"testing"
	"time"

	"github.com/spencercornish/booklab/internal/db"
	"github.com/spencercornish/booklab/internal/display"
)

// Friday 2030-11-22, Denver (behind UTC so date math is exercised).
var signLoc = mustLoc("America/Denver")

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

func at(day, hour, min int) time.Time {
	return time.Date(2030, 11, day, hour, min, 0, 0, signLoc)
}

func clockOf(h, m int) time.Time { return time.Date(2000, 1, 1, h, m, 0, 0, time.UTC) }

func signSettings() *db.Settings {
	return &db.Settings{
		ResourceName:  "Darkroom",
		Timezone:      "America/Denver",
		BookableStart: clockOf(10, 0),
		BookableEnd:   clockOf(18, 0),

		DisplayFreeHeadline:        "OPEN",
		DisplayFreePreopenHeadline: "FREE TODAY",
		DisplayFreeNote:            "Nothing booked today",
		DisplayFreeMessages:        []string{"The whole day is yours.", "Come make something."},
	}
}

func booking(name string, start, end time.Time) *db.Booking {
	return &db.Booking{Name: name, StartTime: start, EndTime: end, Status: db.BookingStatusConfirmed}
}

// storedDate mimics a DATE column scanned by pgx: UTC midnight of the calendar date.
func storedDate(day int) time.Time { return time.Date(2030, 11, day, 0, 0, 0, 0, time.UTC) }

func runSign(now time.Time, bookings []*db.Booking, closures []*db.Closure) signResult {
	return buildSign(signInput{
		Now: now, Settings: signSettings(), Loc: signLoc,
		Bookings: bookings, Closures: closures,
		OpenInterval: 5 * time.Minute,
	})
}

func TestBuildSign_inUse(t *testing.T) {
	bs := []*db.Booking{
		booking("Maya Rodriguez", at(22, 12, 0), at(22, 14, 0)),
		booking("jon paul smith", at(22, 14, 0), at(22, 15, 0)),
	}
	res := runSign(at(22, 13, 10), bs, nil)
	v := res.View

	if v.Status != display.StatusInUse || v.Headline != "IN USE" {
		t.Fatalf("status = %v %q", v.Status, v.Headline)
	}
	if v.Detail != "until 2:00 PM" || v.DetailStrong != "Maya R." {
		t.Fatalf("detail = %q / %q", v.Detail, v.DetailStrong)
	}
	// Back-to-back booking pushes the next free time to 3 PM.
	if v.Next != "Next open: 3:00 PM" {
		t.Fatalf("next = %q", v.Next)
	}
	if v.DayLabel != "FRI NOV 22" {
		t.Fatalf("day label = %q", v.DayLabel)
	}
	if len(v.Rows) != 8 {
		t.Fatalf("rows = %d, want 8", len(v.Rows))
	}
	want := []struct {
		label string
		state display.RowState
		text  string
		cur   bool
		past  bool
	}{
		{"10 AM", display.RowOpen, "", false, true},
		{"11 AM", display.RowOpen, "", false, true},
		{"12 PM", display.RowBooked, "Maya R.", false, true},
		{"1 PM", display.RowBooked, "Maya R.", true, false},
		{"2 PM", display.RowBooked, "Jon S.", false, false},
		{"3 PM", display.RowOpen, "", false, false},
	}
	for i, w := range want {
		r := v.Rows[i]
		if r.Label != w.label || r.State != w.state || r.Text != w.text || r.Current != w.cur || r.Past != w.past {
			t.Errorf("row %d = %+v, want %+v", i, r, w)
		}
	}
	// Wakes just after the 2 PM booking edge, capped at the open interval.
	if res.RefreshAfter != 5*time.Minute {
		t.Fatalf("refresh = %v", res.RefreshAfter)
	}
}

func TestBuildSign_refreshLandsOnEdges(t *testing.T) {
	bs := []*db.Booking{booking("A B", at(22, 12, 0), at(22, 14, 0))}
	res := runSign(at(22, 13, 58), bs, nil)
	if want := 2*time.Minute + 20*time.Second; res.RefreshAfter != want {
		t.Fatalf("refresh = %v, want %v", res.RefreshAfter, want)
	}
}

func TestBuildSign_open(t *testing.T) {
	bs := []*db.Booking{booking("Alex", at(22, 16, 0), at(22, 17, 0))}
	v := runSign(at(22, 11, 30), bs, nil).View
	if v.Status != display.StatusOpen || v.Detail != "free until 4:00 PM" || v.Next != "Closes 6:00 PM" {
		t.Fatalf("got %v %q %q", v.Status, v.Detail, v.Next)
	}
	if v.Rows[6].Text != "Alex" {
		t.Fatalf("single-word name should be kept: %q", v.Rows[6].Text)
	}

	v = runSign(at(22, 17, 30), bs, nil).View
	if v.Detail != "free until 6:00 PM" || v.Next != "" {
		t.Fatalf("open until close: %q %q", v.Detail, v.Next)
	}
}

func TestBuildSign_beforeOpening(t *testing.T) {
	res := runSign(at(22, 8, 0), nil, nil)
	v := res.View
	if v.Status != display.StatusClosed || v.Detail != "opens 10:00 AM" || v.DetailStrong != "today" {
		t.Fatalf("got %v %q %q", v.Status, v.Detail, v.DetailStrong)
	}
	if v.DayLabel != "FRI NOV 22" || len(v.Rows) != 8 || v.Rows[0].Past || v.Rows[0].Current {
		t.Fatalf("timeline should show today, untouched: %q %+v", v.DayLabel, v.Rows[0])
	}
	if res.RefreshAfter != time.Hour {
		t.Fatalf("refresh = %v, want 1h cap", res.RefreshAfter)
	}
	// 9:30 → wake at 9:45, 15 minutes before opening.
	if r := runSign(at(22, 9, 30), nil, nil).RefreshAfter; r != 15*time.Minute {
		t.Fatalf("refresh near opening = %v", r)
	}
	// A long refresh interval must not swallow the pre-open wake: inside the
	// 15-minute window the sign still wakes at opening, not an hour later.
	long := signInput{
		Now: at(22, 9, 50), Settings: signSettings(), Loc: signLoc,
		OpenInterval: time.Hour,
	}
	if r := buildSign(long).RefreshAfter; r != 10*time.Minute+20*time.Second {
		t.Fatalf("refresh at 9:50 with a 60-minute interval = %v, want 10m20s", r)
	}
	// Before the window, a long interval still caps at hourly check-ins.
	long.Now = at(22, 8, 0)
	if r := buildSign(long).RefreshAfter; r != time.Hour {
		t.Fatalf("refresh at 8:00 with a 60-minute interval = %v, want 1h", r)
	}
}

func TestBuildSign_freeDay(t *testing.T) {
	// Open, nothing booked today. A booking tomorrow doesn't count.
	tomorrow := []*db.Booking{booking("Maya Rodriguez", at(23, 10, 0), at(23, 12, 0))}
	v := runSign(at(22, 13, 10), tomorrow, nil).View
	fd := v.FreeDay
	if fd == nil {
		t.Fatal("expected the free-day screen")
	}
	if fd.Headline != "OPEN" || fd.Detail != "Free until 6:00 PM" || fd.Note != "Nothing booked today" || fd.Message == "" {
		t.Fatalf("free day = %+v", fd)
	}
	// 10 AM-6 PM: nine marks, labelled at the ends with AM/PM.
	if len(fd.Ticks) != 9 || fd.Ticks[0].Label != "10 AM" || fd.Ticks[1].Label != "11" || fd.Ticks[8].Label != "6 PM" || fd.Ticks[8].At != 1 {
		t.Fatalf("ticks = %+v", fd.Ticks)
	}
	// 1:10 rounds down to 1:00, three hours into an eight-hour day.
	if fd.Now != 3.0/8 {
		t.Fatalf("now = %v, want %v", fd.Now, 3.0/8)
	}
	// The marker moves with the updated stamp, not on every wake.
	if b := runSign(at(22, 13, 14), tomorrow, nil).View.FreeDay; b.Now != fd.Now {
		t.Fatalf("now marker churned within a quarter hour: %v vs %v", b.Now, fd.Now)
	}
	// The regular fields are still filled in.
	if v.Status != display.StatusOpen || len(v.Rows) != 8 {
		t.Fatalf("regular view: %v, %d rows", v.Status, len(v.Rows))
	}

	// Before opening: no "now" marker yet.
	fd = runSign(at(22, 8, 0), nil, nil).View.FreeDay
	if fd == nil || fd.Headline != "FREE TODAY" || fd.Detail != "Opens 10:00 AM" || fd.Now >= 0 {
		t.Fatalf("before opening = %+v", fd)
	}

	// Same message all day, so it doesn't churn the image.
	if a, b := runSign(at(22, 10, 5), nil, nil).View.FreeDay.Message, runSign(at(22, 17, 55), nil, nil).View.FreeDay.Message; a != b {
		t.Fatalf("message changed during the day: %q vs %q", a, b)
	}
}

func TestBuildSign_freeDayTextFromSettings(t *testing.T) {
	s := signSettings()
	s.DisplayFreeHeadline = "COME ON IN"
	s.DisplayFreePreopenHeadline = "ALL YOURS"
	s.DisplayFreeNote = ""
	s.DisplayFreeMessages = []string{"one", "two", "three"}
	in := signInput{Now: at(22, 12, 0), Settings: s, Loc: signLoc}

	fd := buildSign(in).View.FreeDay
	// Nov 22, 2030 is day 326 of the year: 326 % 3 = 2.
	if fd.Headline != "COME ON IN" || fd.Note != "" || fd.Message != "three" {
		t.Fatalf("open = %+v", fd)
	}
	// The next day rotates to the next message.
	in.Now = at(23, 12, 0)
	if fd := buildSign(in).View.FreeDay; fd.Message != "one" {
		t.Fatalf("next day's message = %q, want %q", fd.Message, "one")
	}
	in.Now = at(22, 8, 0)
	if fd := buildSign(in).View.FreeDay; fd.Headline != "ALL YOURS" {
		t.Fatalf("before opening headline = %q", fd.Headline)
	}

	// No messages: none shown. Blank headlines fall back to the defaults.
	s.DisplayFreeMessages = nil
	s.DisplayFreeHeadline = ""
	in.Now = at(22, 12, 0)
	if fd := buildSign(in).View.FreeDay; fd.Message != "" || fd.Headline != "OPEN" {
		t.Fatalf("empty settings = %+v", fd)
	}
}

func TestBuildSign_notFreeDay(t *testing.T) {
	st, et := clockOf(12, 0), clockOf(13, 0)
	cases := map[string]struct {
		now      time.Time
		bookings []*db.Booking
		closures []*db.Closure
	}{
		"upcoming booking": {at(22, 11, 0), []*db.Booking{booking("A B", at(22, 15, 0), at(22, 16, 0))}, nil},
		// The day had a booking; the sign keeps showing it in the timeline.
		"finished booking": {at(22, 15, 0), []*db.Booking{booking("A B", at(22, 10, 0), at(22, 11, 0))}, nil},
		"partial closure":  {at(22, 11, 0), nil, []*db.Closure{{StartDate: storedDate(22), EndDate: storedDate(22), StartTime: &st, EndTime: &et}}},
		// After hours the sign shows tomorrow, which uses the regular layout.
		"after hours": {at(22, 19, 0), nil, nil},
	}
	for name, tc := range cases {
		if fd := runSign(tc.now, tc.bookings, tc.closures).View.FreeDay; fd != nil {
			t.Errorf("%s: got free-day screen %+v", name, fd)
		}
	}
}

func TestFreeDayTicks(t *testing.T) {
	day := signDay{Date: at(22, 0, 0), Start: at(22, 9, 30), End: at(22, 17, 30)}
	ticks := freeDayTicks(day, signLoc)
	if len(ticks) != 9 || ticks[0].Label != "9:30 AM" || ticks[1].Label != "10:30" || ticks[8].Label != "5:30 PM" {
		t.Fatalf("half-hour ticks = %+v", ticks)
	}

	// A 6 AM-10 PM day thins the inner labels; the ends keep theirs.
	day = signDay{Date: at(22, 0, 0), Start: at(22, 6, 0), End: at(22, 22, 0)}
	ticks = freeDayTicks(day, signLoc)
	if len(ticks) != 17 || ticks[0].Label != "6 AM" || ticks[1].Label != "" || ticks[2].Label != "8" || ticks[16].Label != "10 PM" {
		t.Fatalf("long-day ticks = %+v", ticks)
	}

	// A closing time 15 minutes past the hour drops the crowded mark before it.
	day = signDay{Date: at(22, 0, 0), Start: at(22, 10, 0), End: at(22, 14, 15)}
	ticks = freeDayTicks(day, signLoc)
	if n := len(ticks); ticks[n-2].Label != "" || ticks[n-1].Label != "2:15 PM" {
		t.Fatalf("short last hour ticks = %+v", ticks)
	}
}

func TestUpdatedLabel(t *testing.T) {
	if got := updatedLabel(at(22, 14, 14)); got != "updated 2:00 PM" {
		t.Fatalf("updatedLabel(2:14) = %q", got)
	}
	if got := updatedLabel(at(22, 14, 59)); got != "updated 2:45 PM" {
		t.Fatalf("updatedLabel(2:59) = %q", got)
	}
	// Every wake within the same quarter hour renders identical bytes, so the
	// content hash (and filename) only changes at coarse boundaries.
	a := runSign(at(22, 14, 1), nil, nil).View
	b := runSign(at(22, 14, 14), nil, nil).View
	if a.Updated != b.Updated {
		t.Fatalf("updated stamp churned within a quarter hour: %q vs %q", a.Updated, b.Updated)
	}
}

func TestBuildSign_afterHoursShowsTomorrow(t *testing.T) {
	bs := []*db.Booking{booking("Maya Rodriguez", at(23, 10, 0), at(23, 11, 0))}
	v := runSign(at(22, 19, 0), bs, nil).View
	if v.Status != display.StatusClosed || v.Detail != "opens 10:00 AM" || v.DetailStrong != "tomorrow" {
		t.Fatalf("got %v %q %q", v.Status, v.Detail, v.DetailStrong)
	}
	if v.DayLabel != "TOMORROW · SAT NOV 23" {
		t.Fatalf("day label = %q", v.DayLabel)
	}
	if v.Rows[0].State != display.RowBooked || v.Rows[0].Past {
		t.Fatalf("tomorrow's first row = %+v", v.Rows[0])
	}
}

func TestBuildSign_closureDaySkipsAhead(t *testing.T) {
	reason := "Chemistry change"
	cs := []*db.Closure{{StartDate: storedDate(22), EndDate: storedDate(24), AllDay: true, Reason: &reason}}
	v := runSign(at(22, 12, 0), nil, cs).View
	if v.Status != display.StatusClosed || v.Detail != "opens 10:00 AM" || v.DetailStrong != "Mon, Nov 25" {
		t.Fatalf("got %v %q %q", v.Status, v.Detail, v.DetailStrong)
	}
	if v.Next != "Today: Chemistry change" || v.DayLabel != "MON NOV 25" {
		t.Fatalf("next %q day %q", v.Next, v.DayLabel)
	}
}

func TestBuildSign_noUpcomingHours(t *testing.T) {
	cs := []*db.Closure{{StartDate: storedDate(1), EndDate: time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC), AllDay: true}}
	v := runSign(at(22, 12, 0), nil, cs).View
	if v.EmptyMessage == "" || len(v.Rows) != 0 {
		t.Fatalf("expected empty timeline, got %+v", v)
	}
}

func TestBuildSign_partialClosure(t *testing.T) {
	st, et := clockOf(12, 0), clockOf(14, 0)
	reason := "Cleaning"
	cs := []*db.Closure{{StartDate: storedDate(22), EndDate: storedDate(22), StartTime: &st, EndTime: &et, Reason: &reason}}

	v := runSign(at(22, 12, 30), nil, cs).View
	if v.Status != display.StatusClosed || v.Detail != "until 2:00 PM" || v.DetailStrong != "Cleaning" || v.Next != "Then free until closing" {
		t.Fatalf("got %v %q %q %q", v.Status, v.Detail, v.DetailStrong, v.Next)
	}
	if v.Rows[2].State != display.RowClosed || v.Rows[3].State != display.RowClosed || v.Rows[4].State != display.RowOpen {
		t.Fatalf("rows = %+v", v.Rows[2:5])
	}

	v = runSign(at(22, 10, 30), nil, cs).View
	if v.Status != display.StatusOpen || v.Detail != "free until 12:00 PM" {
		t.Fatalf("open before closure: %v %q", v.Status, v.Detail)
	}
}

func TestBuildSign_partialClosureUntilClose(t *testing.T) {
	reason := "Cleaning"
	// A closure that reaches closing time (or runs past it) is still a closure,
	// not a booking, and the detail line should stop at closing time.
	for _, endHour := range []int{18, 19} {
		st, et := clockOf(16, 0), clockOf(endHour, 0)
		cs := []*db.Closure{{StartDate: storedDate(22), EndDate: storedDate(22), StartTime: &st, EndTime: &et, Reason: &reason}}
		v := runSign(at(22, 16, 30), nil, cs).View
		if v.Detail != "until 6:00 PM" || v.Next != "Closed until closing" {
			t.Fatalf("closure ending at %02d:00: %q / %q", endHour, v.Detail, v.Next)
		}
	}

	// If a booking picks up after the closure and runs to closing, the room is
	// booked, not merely closed.
	st, et := clockOf(16, 0), clockOf(17, 0)
	cs := []*db.Closure{{StartDate: storedDate(22), EndDate: storedDate(22), StartTime: &st, EndTime: &et}}
	bs := []*db.Booking{booking("A B", at(22, 17, 0), at(22, 18, 0))}
	if got := runSign(at(22, 16, 30), bs, cs).View.Next; got != "Booked until closing" {
		t.Fatalf("closure then booking: %q", got)
	}
}

func TestBuildSign_thenFreeUntil(t *testing.T) {
	bs := []*db.Booking{
		booking("A B", at(22, 10, 0), at(22, 11, 0)),
		booking("C D", at(22, 13, 0), at(22, 14, 0)),
	}
	v := runSign(at(22, 10, 15), bs, nil).View
	if v.Detail != "until 11:00 AM" || v.Next != "Then free until 1:00 PM" {
		t.Fatalf("got %q / %q", v.Detail, v.Next)
	}
}

func TestBuildSign_bookedUntilClose(t *testing.T) {
	bs := []*db.Booking{booking("A B", at(22, 16, 0), at(22, 18, 0))}
	v := runSign(at(22, 16, 30), bs, nil).View
	if v.Next != "Booked until closing" {
		t.Fatalf("next = %q", v.Next)
	}
}

func TestShortName(t *testing.T) {
	cases := map[string]string{
		"Maya Rodriguez":      "Maya R.",
		"  maya   rodriguez ": "Maya R.",
		"Mary Ann Smith":      "Mary S.",
		"Cher":                "Cher",
		"":                    "",
		"Zoë Ålund":           "Zoë Å.",
		"Bob 3rd":             "Bob",
	}
	for in, want := range cases {
		if got := shortName(in); got != want {
			t.Errorf("shortName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildSign_neverShowsEmail(t *testing.T) {
	b := booking("Maya Rodriguez", at(22, 12, 0), at(22, 13, 0))
	b.Email = "maya@example.com"
	v := runSign(at(22, 12, 10), []*db.Booking{b}, nil).View
	for _, s := range []string{v.Detail, v.DetailStrong, v.Next} {
		if strings.Contains(s, "@") || strings.Contains(s, "Rodriguez") {
			t.Fatalf("personal data leaked: %q", s)
		}
	}
	for _, r := range v.Rows {
		if strings.Contains(r.Text, "Rodriguez") {
			t.Fatalf("full name leaked in row: %q", r.Text)
		}
	}
}

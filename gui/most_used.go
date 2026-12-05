package main

import (
	"sort"
	"strings"
	"time"
)

// connectedAtMillis parses a stored RFC3339 connect timestamp. The value is
// used only for ordering; an unparsable/empty stamp sorts as zero.
func connectedAtMillis(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// rankProfilesByUsage orders profiles for the "most used" windows shared by
// the tray menu and the Servers rail. Successful connects come first, then
// the most recent connect, then display name (case-insensitive), and finally
// the ID so two otherwise identical rows always sort the same way.
//
// The frontend mirrors this comparator in frontend/src/mostUsed.ts; keep the
// two in sync so the tray and the rail always show the same 25 rows.
func rankProfilesByUsage(profiles []Profile) []Profile {
	ranked := make([]Profile, len(profiles))
	copy(ranked, profiles)
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.ConnectCount != b.ConnectCount {
			return a.ConnectCount > b.ConnectCount
		}
		at, bt := connectedAtMillis(a.LastConnectedAt), connectedAtMillis(b.LastConnectedAt)
		if at != bt {
			return at > bt
		}
		an, bn := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if an != bn {
			return an < bn
		}
		return a.ID < b.ID
	})
	return ranked
}

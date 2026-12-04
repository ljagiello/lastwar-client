package game

import "testing"

// TestTables40863SeasonSevenRows pins Season 7 rows that tables 40863 add or change over 40413 and
// that the season features read, so a regeneration from an older dump fails here (40413 lacks the
// config and activity rows and has the old trend targets; 40589, which the 1.0.371 app bundles,
// lacks the two activity rows):
//   - lw_season 1569-1616 are new Season 7 (MummyV2) configs, achievements group 9000, trends
//     group 70 (season-dailies, season-achievements) and week card 10014 (the core collect's
//     current card row); 1569 is one of them;
//   - lw_season_trends group 70 moved its targets: 600 is 1,000,000 (was 2,000,000) and 607 is
//     500,000 (was 100,000), and season-trends claims when count >= target;
//   - activity 1071034 is a Season 7 sign-in calendar (type 158, sign-in) and 94323 the Season 7
//     Alliance Drill (type 202, alliance-boss-dig).
func TestTables40863SeasonSevenRows(t *testing.T) {
	want := seasonConfigRow{season: 7, typ: 4, type1: 1, achievements: 9000, trends: 70, weekCard: 10014}
	if got, ok := seasonConfigTable[1569]; !ok || got != want {
		t.Errorf("seasonConfigTable[1569] = %+v, %v; want %+v", got, ok, want)
	}
	for id, target := range map[int32]int32{600: 1000000, 607: 500000} {
		if got, ok := seasonTrendTable[id]; !ok || got.target != target {
			t.Errorf("seasonTrendTable[%d] = %+v, %v; want target %d", id, got, ok, target)
		}
	}
	for id, typ := range map[int32]int32{1071034: actTypeSignIn, 94323: actTypeAllyDrill} {
		if got, ok := activityTypeOf(id); !ok || got != typ {
			t.Errorf("activityTypeOf(%d) = %d, %v; want %d", id, got, ok, typ)
		}
	}
}

package game

import (
	"slices"
	"strings"
	"testing"

	"lastwar-client/internal/sfs"
)

// seasonGreenActivity is table activity's Season 7 Season Green row (tables 40863: type 246).
const seasonGreenActivity = 1201013

// seasonGreenReply is a season.green.city.activity.progress.info reply (Lua 845
// SeasonGreenManager.lua:377-391): greenCityNumber, rewardRecord (claimed indexes) and rewardInfo
// {index, num} pairs.
func seasonGreenReply(count int64, claimed []int32, rewards ...[2]int64) *sfs.SFSObject {
	var list []*sfs.SFSObject
	for _, r := range rewards {
		list = append(list, obj("index", int32(r[0]), "num", r[1], "reward", []*sfs.SFSObject{}))
	}
	o := obj("greenCityNumber", count, "rewardInfo", list)
	o.PutIntArray("rewardRecord", claimed)
	return o
}

// seasonGreenS7 answers 25 green cities against thresholds 10, 20, 30 with index 1 claimed: index 2
// is due.
func seasonGreenS7(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
	if cmd == seasonGreenInfoCmd {
		return seasonGreenReply(25, []int32{1}, [2]int64{1, 10}, [2]int64{2, 20}, [2]int64{3, 30})
	}
	return obj("index", p.GetInt("index"), "reward", []*sfs.SFSObject{})
}

func seasonGreenInit(season int32) *Init {
	return evWithSeason(evInit(30, evActivity(seasonGreenActivity)), season)
}

func TestSeasonGreenRowIsTheSeasonGreen(t *testing.T) {
	if r, ok := activityRowOf(seasonGreenActivity); !ok || r.typ != seasonGreenActType {
		t.Errorf("activity %d = %+v, %v; want a type-%d row", seasonGreenActivity, r, ok, seasonGreenActType)
	}
}

func TestSeasonGreenClaimsReachedRewards(t *testing.T) {
	withEvNow(t, evTestNow)
	for _, season := range []int32{3, 7} { // the two Mummy (type 4) seasons
		conn, fake := startEvFake(t, seasonGreenS7)
		if err := runSeasonGreenRewards(conn, seasonGreenInit(season)); err != nil {
			t.Fatal(err)
		}
		reqs := fake.requests()
		if got := strings.Join(fake.cmds(), ","); got != seasonGreenInfoCmd+","+seasonGreenRewardCmd {
			t.Fatalf("S%d: sent %q, want the progress info and one claim", season, got)
		}
		if keys := reqs[0].Params.Keys(); slices.ContainsFunc(keys, func(k string) bool { return k != "_id" }) {
			t.Errorf("S%d: progress info params %v, want none", season, keys)
		}
		seasonParamIs(t, reqs[1].Params, "index", sfs.SFSInt, int32(2))
	}
}

func TestSeasonGreenDue(t *testing.T) {
	reached := func(record func(o *sfs.SFSObject)) *sfs.SFSObject {
		o := obj("greenCityNumber", int64(30), "rewardInfo", []*sfs.SFSObject{obj("index", 1, "num", int64(10))})
		record(o)
		return o
	}
	for _, c := range []struct {
		name    string
		info    *sfs.SFSObject
		want    []int64
		skipped int
		ok      bool
	}{
		{"reached and unclaimed", seasonGreenReply(30, nil, [2]int64{1, 10}, [2]int64{2, 30}, [2]int64{3, 31}), []int64{1, 2}, 0, true},
		{"claimed is skipped", seasonGreenReply(30, []int32{1, 2}, [2]int64{1, 10}, [2]int64{2, 30}), nil, 0, true},
		{"no count is 0", obj("rewardInfo", []*sfs.SFSObject{obj("index", 1, "num", int64(1))}), nil, 0, true},
		{"zero target with no count", obj("rewardInfo", []*sfs.SFSObject{obj("index", 1, "num", int64(0))}), []int64{1}, 0, true},
		{"entry without num or index", obj("greenCityNumber", int64(9), "rewardInfo", []*sfs.SFSObject{obj("index", 1), obj("num", int64(1))}), nil, 2, true},
		{"no rewardRecord", reached(func(o *sfs.SFSObject) {}), []int64{1}, 0, true},
		{"rewardRecord as SFSArray", reached(func(o *sfs.SFSObject) { o.PutSFSArray("rewardRecord", seasonGreenArray(int32(1))) }), nil, 0, true},
		{"rewardRecord a string", reached(func(o *sfs.SFSObject) { o.PutUtfString("rewardRecord", "1") }), nil, 0, false},
		{"rewardRecord with a non-number", reached(func(o *sfs.SFSObject) { o.PutSFSArray("rewardRecord", seasonGreenArray("x")) }), nil, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			count, _ := evNum(c.info, "greenCityNumber")
			got, skipped, ok := seasonGreenDue(c.info, count)
			if !slices.Equal(got, c.want) || skipped != c.skipped || ok != c.ok {
				t.Errorf("due %v, skipped %d, ok %v; want %v, %d, %v", got, skipped, ok, c.want, c.skipped, c.ok)
			}
		})
	}
}

// seasonGreenArray is an SFSArray of an Int or a UtfString item.
func seasonGreenArray(v any) *sfs.SFSArray {
	a := sfs.NewSFSArray()
	switch x := v.(type) {
	case int32:
		a.AddInt(x)
	case string:
		a.AddValue(sfs.SFSValue{Type: sfs.SFSUtfString, Val: x})
	}
	return a
}

// TestSeasonGreenUnreadableRecordSendsNothing: a rewardRecord the client could not walk claims
// nothing, rather than every reached reward.
func TestSeasonGreenUnreadableRecordSendsNothing(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		o := seasonGreenReply(30, nil, [2]int64{1, 10}, [2]int64{2, 20})
		o.PutUtfString("rewardRecord", "1;2")
		return o
	})
	if err := runSeasonGreenRewards(conn, seasonGreenInit(7)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonGreenInfoCmd {
		t.Errorf("sent %q, want only the progress info", got)
	}
}

func TestSeasonGreenSkips(t *testing.T) {
	withEvNow(t, evTestNow)
	noCfg := seasonGreenInit(7)
	noCfg.Object("playerServerSeasonInfo").PutInt("seasonConfigId", 0)
	endsNow := evActivity(seasonGreenActivity)
	endsNow.PutLong("endTime", evTestNow.UnixMilli()) // CheckIsSend's 1 s tolerance passes, the season check does not
	noneDue := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return seasonGreenReply(15, []int32{1}, [2]int64{1, 10}, [2]int64{2, 20})
	}
	for name, c := range map[string]struct {
		in    *Init
		reply func(string, *sfs.SFSObject) *sfs.SFSObject
		want  string
	}{
		"out of season":         {evInit(30, evActivity(seasonGreenActivity)), seasonGreenS7, ""},
		"ended season":          {evSeasonEnded(seasonGreenInit(7)), seasonGreenS7, ""}, // config 1477 still reads
		"activity ends now":     {evWithSeason(evInit(30, endsNow), 7), seasonGreenS7, ""},
		"no Season Green":       {evWithSeason(evInit(30), 7), seasonGreenS7, ""},
		"not a Mummy season":    {seasonGreenInit(6), seasonGreenS7, ""},
		"Desert season":         {seasonGreenInit(1), seasonGreenS7, ""},
		"season config unknown": {noCfg, seasonGreenS7, ""},
		"nothing claimable":     {seasonGreenInit(7), noneDue, seasonGreenInfoCmd},
	} {
		t.Run(name, func(t *testing.T) {
			conn, fake := startEvFake(t, c.reply)
			if err := runSeasonGreenRewards(conn, c.in); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(fake.cmds(), ","); got != c.want {
				t.Errorf("sent %q, want %q", got, c.want)
			}
		})
	}
}

func TestSeasonGreenErrorStops(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonGreenRewardCmd {
			return evErr("E7")
		}
		return seasonGreenReply(40, nil, [2]int64{1, 10}, [2]int64{2, 20})
	})
	if err := runSeasonGreenRewards(conn, seasonGreenInit(7)); err == nil || !strings.Contains(err.Error(), "E7") {
		t.Errorf("err = %v, want E7", err)
	}
	if n := len(fake.only(seasonGreenRewardCmd)); n != 1 {
		t.Errorf("sent %d claims, want 1: an error stops the claims", n)
	}
	// An errorCode on the progress info sends no claim and is the run's error.
	conn, fake = startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject { return evErr("E8") })
	if err := runSeasonGreenRewards(conn, seasonGreenInit(7)); err == nil || !strings.Contains(err.Error(), "E8") {
		t.Errorf("info refused: err = %v, want E8", err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonGreenInfoCmd {
		t.Errorf("info refused: sent %q, want only the info", got)
	}
}

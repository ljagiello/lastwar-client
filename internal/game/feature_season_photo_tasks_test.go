package game

import (
	"strings"
	"testing"

	"lastwar-client/internal/sfs"
)

// seasonPhotoActivity is table activity's Season 7 photo row (tables 40863: type 253, para 30002).
const seasonPhotoActivity = 1201029

// seasonPhotoTaskReply is a view.season.photo.taskList reply with photoTaskArr {taskId, state}
// pairs (Lua 845 ViewSeasonPhotoTasklistMessage.lua:9-24).
func seasonPhotoTaskReply(tasks ...[2]int32) *sfs.SFSObject {
	var list []*sfs.SFSObject
	for _, t := range tasks {
		list = append(list, obj("taskId", t[0], "state", t[1], "reward", []*sfs.SFSObject{}))
	}
	return obj("activityId", int32(seasonPhotoActivity), "photoTaskArr", list)
}

// seasonPhotoS7 answers the photo task list with 30001 claimable, 30002 claimed and 30003 not done.
func seasonPhotoS7(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
	if cmd == seasonPhotoTaskListCmd {
		return seasonPhotoTaskReply([2]int32{30001, 1}, [2]int32{30002, 2}, [2]int32{30003, 0})
	}
	return obj("photoTaskInfo", obj("taskId", p.GetInt("taskId"), "state", 2))
}

func seasonPhotoInit() *Init {
	return evWithSeason(evInit(30, evActivity(seasonPhotoActivity)), 7)
}

func TestSeasonPhotoTasksRowIsTheSeasonPhoto(t *testing.T) {
	if r, ok := activityRowOf(seasonPhotoActivity); !ok || r.typ != seasonPhotoActType || r.para != "30002" {
		t.Errorf("activity %d = %+v, %v; want a type-%d row reading season_alliance_photo 30002", seasonPhotoActivity, r, ok, seasonPhotoActType)
	}
}

func TestSeasonPhotoTasksClaimsCanReceiveTasks(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, seasonPhotoS7)
	if err := runSeasonPhotoTasks(conn, seasonPhotoInit()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fake.cmds(), ","); got != seasonPhotoTaskListCmd+","+seasonPhotoTaskGetCmd {
		t.Fatalf("sent %q, want the task list and one claim", got)
	}
	reqs := fake.requests()
	seasonParamIs(t, reqs[0].Params, "activityId", sfs.SFSInt, int32(seasonPhotoActivity))
	seasonParamIs(t, reqs[1].Params, "activityId", sfs.SFSInt, int32(seasonPhotoActivity))
	seasonParamIs(t, reqs[1].Params, "taskId", sfs.SFSInt, int32(30001))
}

func TestSeasonPhotoTasksSkips(t *testing.T) {
	withEvNow(t, evTestNow)
	endsNow := evActivity(seasonPhotoActivity)
	endsNow.PutLong("endTime", evTestNow.UnixMilli()) // CheckIsSend's 1 s tolerance passes, the season check does not
	noneDue := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return seasonPhotoTaskReply([2]int32{30001, 2}, [2]int32{30002, 0})
	}
	noList := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return obj("activityId", int32(seasonPhotoActivity))
	}
	noTaskID := func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		return obj("photoTaskArr", []*sfs.SFSObject{obj("state", 1)})
	}
	for name, c := range map[string]struct {
		in    *Init
		reply func(string, *sfs.SFSObject) *sfs.SFSObject
		want  string
	}{
		"out of season":            {evInit(30, evActivity(seasonPhotoActivity)), seasonPhotoS7, ""},
		"no photo activity":        {evWithSeason(evInit(30), 7), seasonPhotoS7, ""},
		"activity ends now":        {evWithSeason(evInit(30, endsNow), 7), seasonPhotoS7, ""},
		"nothing claimable":        {seasonPhotoInit(), noneDue, seasonPhotoTaskListCmd},
		"reply without task list":  {seasonPhotoInit(), noList, seasonPhotoTaskListCmd},
		"claimable without taskId": {seasonPhotoInit(), noTaskID, seasonPhotoTaskListCmd},
	} {
		t.Run(name, func(t *testing.T) {
			conn, fake := startEvFake(t, c.reply)
			if err := runSeasonPhotoTasks(conn, c.in); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(fake.cmds(), ","); got != c.want {
				t.Errorf("sent %q, want %q", got, c.want)
			}
		})
	}
}

func TestSeasonPhotoTasksErrorStops(t *testing.T) {
	withEvNow(t, evTestNow)
	conn, fake := startEvFake(t, func(cmd string, p *sfs.SFSObject) *sfs.SFSObject {
		if cmd == seasonPhotoTaskGetCmd {
			return evErr("E7")
		}
		return seasonPhotoTaskReply([2]int32{30001, 1}, [2]int32{30002, 1})
	})
	if err := runSeasonPhotoTasks(conn, seasonPhotoInit()); err == nil || !strings.Contains(err.Error(), "E7") {
		t.Errorf("err = %v, want E7", err)
	}
	if n := len(fake.only(seasonPhotoTaskGetCmd)); n != 1 {
		t.Errorf("sent %d claims, want 1: an error stops the claims", n)
	}
}

// TestSeasonS7FeaturesRegistered: the four D8 features are registered off by default with the
// static-only summary, and run with the progress claims.
func TestSeasonS7FeaturesRegistered(t *testing.T) {
	for _, name := range []string{seasonPhotoFeature, seasonGreenFeature, seasonLastWarFeature, seasonTowerFeature} {
		f, ok := featureRegistry[name]
		if !ok || f.DefaultOn || !strings.HasSuffix(f.Summary, "(static-only, not validated live)") || len(f.Duel) > 0 {
			t.Errorf("feature %q = %+v, %v: want registered, default off, static-only, no duel score", name, f, ok)
		}
		if featurePhase(name) != phaseProgress {
			t.Errorf("%s runs in phase %d, want the progress claims (%d)", name, featurePhase(name), phaseProgress)
		}
	}
}

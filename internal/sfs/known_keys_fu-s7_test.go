package sfs

// Request keys put on the wire by the 1.0.371 audit's Season 7 claims (D8, package fu-s7):
// season-last-war-tasks (internal/game/feature_season_last_war_tasks.go:
// lw.season.activity.eve.decisive.battle.info) and season-tower-rewards
// (internal/game/feature_season_tower_rewards.go: season.tower.reward). activityId, taskId and
// index (season-photo-tasks, season-green-rewards) are classified already. Neither carries a
// credential or PII.
func init() {
	for _, k := range []string{
		"needReward", // the Last War info's constant true flag (Lua 845 GetLastWarActivityInfoMessage.lua:6)
		"stageId",    // a season_tower_stage id, -1 for the group tab (Lua 845 SeasonTowerRewardMessage.lua:6)
	} {
		knownNonSensitiveSFSKeys[k] = true
	}
}

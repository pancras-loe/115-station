package api

import "testing"

func TestChildPeopleTranslationAndPrefix(t *testing.T) {
	refs := map[string]map[string]any{"1": {"Name": "演员甲", "Role": "饰 主角"}}
	people := []any{map[string]any{"Id": "1", "Name": "Actor", "Type": "Actor", "Role": "Hero"}, map[string]any{"Id": "2", "Name": "客串", "Type": "GuestStar", "Role": "医生"}, map[string]any{"Id": "3", "Name": "Guest", "Type": "GuestStar", "Role": "Guest"}}
	cfg := personFillCfg{ZhName: true, RoleTranslate: true}
	if !localizeChildPeople(people, refs, cfg) {
		t.Fatal("not updated")
	}
	if people[0].(map[string]any)["Role"] != "饰 主角" || people[0].(map[string]any)["Name"] != "演员甲" {
		t.Fatal(people)
	}
	if people[1].(map[string]any)["Role"] != "饰 医生" || people[2].(map[string]any)["Role"] != "Guest" {
		t.Fatal("guest altered", people)
	}
	if localizeChildPeople(people, refs, cfg) {
		t.Fatal("not idempotent")
	}
	people[0].(map[string]any)["Role"] = "另一角色"
	localizeChildPeople(people, refs, cfg)
	if people[0].(map[string]any)["Role"] != "饰 另一角色" {
		t.Fatal("overwrote distinct child role")
	}
}

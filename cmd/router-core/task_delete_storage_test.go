package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestSaveTaskDeletionPlainPreservesOtherDataAndHighWater(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	initial := M{
		"tasks": M{
			"2": M{"label": "keep"},
			"9": M{"label": "remove"},
		},
		"settings": M{"theme": "dark"},
	}
	if err := saveProject(file, initial); err != nil {
		t.Fatal(err)
	}
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveTaskDeletion(file, data, []string{"9", "missing"}); err != nil {
		t.Fatal(err)
	}

	data, err = loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	tasks := obj(data["tasks"])
	if len(tasks) != 1 || obj(tasks["2"])["label"] != "keep" {
		t.Fatalf("deletion changed unrelated tasks: %#v", tasks)
	}
	if data["task_high_water"] != float64(9) || obj(data["settings"])["theme"] != "dark" {
		t.Fatalf("deletion lost metadata or high-water mark: %#v", data)
	}

	tasks["10"] = M{"label": "later"}
	if err := saveProject(file, data); err != nil {
		t.Fatal(err)
	}
	data, err = loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	if data["task_high_water"] != float64(10) {
		t.Fatalf("normal save did not advance high-water mark: %#v", data["task_high_water"])
	}
	if err := saveTaskDeletion(file, data, []string{"10"}); err != nil {
		t.Fatal(err)
	}
	data, err = loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	if data["task_high_water"] != float64(10) {
		t.Fatalf("deleting the newest task lowered high-water mark: %#v", data["task_high_water"])
	}
}

func TestSaveTaskDeletionMixedPlainAndVaultStorage(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	if err := saveProject(file, M{
		"tasks":    M{"1": M{"label": "legacy task"}},
		"settings": M{"theme": "dark"},
	}); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	const vaultSecret = "vault-only-task-secret"
	obj(data["tasks"])["7"] = M{"label": vaultSecret}
	if err := saveProject(file, data); err != nil {
		t.Fatal(err)
	}
	if err := saveTaskDeletion(file, data, []string{"1"}); err != nil {
		t.Fatal(err)
	}

	data, err = loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	tasks := obj(data["tasks"])
	if len(tasks) != 1 || obj(tasks["7"])["label"] != vaultSecret {
		t.Fatalf("explicit deletion changed unrelated vault task: %#v", tasks)
	}
	if data["task_high_water"] != float64(7) {
		t.Fatalf("high-water mark omitted deleted legacy task: %#v", data["task_high_water"])
	}

	legacy, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(legacy, []byte(vaultSecret)) {
		t.Fatal("vault-only task was written to plaintext")
	}
	var plain M
	if err := json.Unmarshal(legacy, &plain); err != nil {
		t.Fatal(err)
	}
	if len(obj(plain["tasks"])) != 0 || obj(plain["settings"])["theme"] != "dark" {
		t.Fatalf("legacy removal changed unrelated plaintext state: %#v", plain)
	}

	vaultData, err := vaultRead(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vaultData["task_high_water"] != float64(7) || obj(vaultData["tasks"])["7"] == nil {
		t.Fatalf("vault record lost high-water mark or unrelated task: %#v", vaultData)
	}

	// A normal save after deletion must retain and advance the durable mark.
	obj(data["tasks"])["8"] = M{"label": "second vault task"}
	if err := saveProject(file, data); err != nil {
		t.Fatal(err)
	}
	vaultData, err = vaultRead(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vaultData["task_high_water"] != float64(8) {
		t.Fatalf("normal vault save lost high-water mark: %#v", vaultData["task_high_water"])
	}
	legacy, err = os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(legacy, []byte("second vault task")) {
		t.Fatal("normal vault save wrote a vault task into plaintext")
	}
}

func TestSaveTaskDeletionLockedVaultLeavesLegacyUnchanged(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	if err := saveProject(file, M{"tasks": M{"4": M{"label": "legacy task"}}}); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vaultCall("lock", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := saveTaskDeletion(file, data, []string{"4"}); err == nil {
		t.Fatal("deletion succeeded while the vault was locked")
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatal("locked deletion changed the legacy file")
	}
}

func TestSaveProjectStillRejectsAccidentalProtectedTaskLoss(t *testing.T) {
	_, file := newWebLocalTestProject(t)
	if err := saveProject(file, M{"tasks": M{"5": M{"label": "keep"}}}); err != nil {
		t.Fatal(err)
	}
	webLocalUnlockTest(t)
	data, err := flowProjectState(file)
	if err != nil {
		t.Fatal(err)
	}
	delete(obj(data["tasks"]), "5")
	if err := saveProject(file, data); err == nil {
		t.Fatal("protected save accepted an omitted legacy task")
	}
	data, err = loadProject(file)
	if err != nil {
		t.Fatal(err)
	}
	if obj(data["tasks"])["5"] == nil {
		t.Fatal("failed protected save changed the legacy task")
	}
}

package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestJointLeaseBoundaries(t *testing.T) {
	for _, tc := range []struct {
		mode, who string
		delay     int64
		ok        bool
	}{
		{"auto", "controller", 599, true}, {"auto", "controller", 600, false}, {"auto", "runner", 599, false},
		{"auto", "runner", 600, true}, {"assigned", "runner", 0, true}, {"assigned", "controller", 1000, false},
		{"other", "runner", 601, false}, {"auto", "developer", 601, false}, {"assigned", "runner", -1, false},
	} {
		lease := jointLease{Seen: 100}
		lease.heartbeat(99)
		nonce := "1234567890abcdef"
		if (lease.claim(100+tc.delay, tc.mode, tc.who, nonce) == nil) != tc.ok {
			t.Fatalf("bad claim %+v", tc)
		}
		if tc.ok {
			var recovered jointLease
			wfCheck(t, json.Unmarshal([]byte(mustJSON(lease)), &recovered))
			recovered.heartbeat(20000)
			if recovered != lease {
				t.Fatal("recovery or late heartbeat changed a started lease")
			}
			if recovered.claim(100+tc.delay, tc.mode, tc.who, nonce) == nil || recovered != lease {
				t.Fatal("identical request replay changed or reclaimed the lease")
			}
			if recovered.claim(30000, "assigned", "runner", nonce) == nil || recovered != lease ||
				recovered.claim(30001, "auto", "runner", "0000000000000000") == nil || recovered != lease {
				t.Fatal("already started lease changed or was reacquired")
			}
		} else if lease.Started {
			t.Fatal("failed claim wrote start")
		}
	}
}

func fixturePrincipal(t *testing.T, id int, tag string) {
	t.Helper()
	wfCheck(t, os.MkdirAll(accountHome(id), 0700))
	body := base64.RawURLEncoding.EncodeToString([]byte(mustJSON(M{"https://api.openai.com/auth": M{"chatgpt_user_id": tag}})))
	wfCheck(t, writeMap(filepath.Join(accountHome(id), "auth.json"), M{"tokens": M{"access_token": "fixture", "id_token": "test." + body + ".fixture"}}))
}
func setJointDefault(t *testing.T, id int) {
	t.Helper()
	dest := filepath.Join(defaultCodexHome(), "auth.json")
	wfCheck(t, os.MkdirAll(defaultCodexHome(), 0700))
	if existsEntry(dest) {
		wfCheck(t, os.Remove(dest))
	}
	wfCheck(t, os.Symlink(filepath.Join(accountHome(id), "auth.json"), dest))
}
func jointAccountsFixture(t *testing.T) {
	t.Helper()
	var rows []M
	for i, subject := range []string{"developer", "reviewer", "final", "reviewer"} {
		fixturePrincipal(t, i+1, subject)
		rows = append(rows, M{"id": i + 1, "name": "fixture", "home": accountHome(i + 1)})
	}
	wfCheck(t, writeMap(accountConfigPath(), M{"accounts": rows}))
	setJointDefault(t, 1)
}
func TestWorkflowJointBroker(t *testing.T) {
	for _, mode := range []string{"assigned", "auto", "reconnect"} {
		t.Run(mode, func(t *testing.T) {
			dir, pair := jointTestProject(t)
			t.Setenv("WEB_BATCH_JOINT_PAIR", "1")
			jointAccountsFixture(t)
			prev := localWaitResource
			localWaitResource = func() string { return "" }
			t.Cleanup(func() { localWaitResource = prev })
			mock := `#!/bin/sh
set -eu
case " $* " in
 *" exec "*) ;;
 *) exit 0 ;;
esac
input=$(cat)
case " $* " in
 *" read-only "*)
  tip=$(git rev-parse HEAD | cut -c1-12)
  case "$input" in *"开发端 $tip"*"scripts/verify quick"*"审核端 $tip"*"scripts/verify full"*) ;; *) exit 81;; esac
  case "$input" in *独立终审员*)
   test "$CODEX_HOME" = "$HOME/.codex-router/account-3"
   if [ "$EXPECT_MODEL" = yes ]; then
     echo "$*" | grep -q -- '--model fixture-v2'
   else
     case "$*" in *--model*) exit 70;; esac
   fi
   echo final >>"$HOME/final-count";; esac
  while [ "$1" != "-o" ];do shift;done
  echo '{"pass":true,"findings":[]}' > "$2"
  ;;
 *) echo 2 >api/version; echo 2 >client/version;;
esac
`
			wfCheck(t, os.WriteFile(filepath.Join(strings.Split(os.Getenv("PATH"), ":")[0], "codex"), []byte(mock), 0700))
			targetMode := mode
			if mode == "reconnect" {
				targetMode = "auto"
			}
			spec := workflowSpec{Joint: true, Steps: []workflowStep{{Goal: "synchronize two repositories"}}, FinalPolicy: &jointPolicy{Mode: targetMode, Node: "b", Account: 3, Model: "fixture-v2"}}
			t.Setenv("EXPECT_MODEL", "yes")
			if targetMode == "auto" {
				spec.FinalPolicy.Account = 0
			}
			if mode == "reconnect" {
				t.Setenv("EXPECT_MODEL", "no")
			}
			w := wfSubmit(t, spec)
			local := workflowStore{}
			advance := func(id int) {
				setJointDefault(t, id)
				r, e := pair.read(w.ID)
				wfCheck(t, e)
				cap := workflowCapacity{nodes: []M{{"name": "a", "online": true, "workspace": true, "account": "ready", "quota": 8}, {"name": "b", "online": true, "workspace": true, "account": "ready", "quota": 8}}, occupied: map[string]bool{}}
				wfCheck(t, pair.advance(r, cap))
				if r.Phase == "blocked" || r.Jobs[0].Phase == "blocked" {
					t.Fatalf("stage %d: %s %s", id, r.Reason, r.Jobs[0].Reason)
				}
			}
			advance(1)
			advance(2)
			remote, e := pair.read(w.ID)
			wfCheck(t, e)
			if remote.Phase != "final_pending" || remote.Final == nil {
				t.Fatalf("pair did not nominate: %s", remote.Phase)
			}
			if _, _, _, e := remote.artifact(0); e == nil {
				t.Fatal("early receipt")
			}
			if _, _, e := jointFinalAccount(4, w.ID); e == nil {
				t.Fatal("duplicate login accepted")
			}
			if _, _, e := jointFinalAccount(2, w.ID); e == nil {
				t.Fatal("default login accepted")
			}
			if list, err := pair.fleetFinals(nil); err != nil || !strings.Contains(list, w.ID) || strings.Contains(list, remote.Broker.Dev) {
				t.Fatal("scheduler board did not list the task safely")
			}
			if _, err := pair.fleetFinals([]string{w.ID, "cancel", "--confirm", "stale"}); err == nil {
				t.Fatal("stale scheduler command applied")
			}
			if mode == "auto" {
				_, e = pair.tick()
				wfCheck(t, e)
				pending, e := pair.read(w.ID)
				wfCheck(t, e)
				if pending.Broker.Lease.Started {
					t.Fatal("early takeover")
				}
				// Simulate controller outage without manipulating the wall clock.
				pending.Broker.Lease.Seen = time.Now().Unix() - 601
				wfCheck(t, pair.save(pending))
				wfCheck(t, pair.controllerBeat(w.ID, remote.identity()))
				_, e = pair.tick()
				wfCheck(t, e)
				pending, e = pair.read(w.ID)
				wfCheck(t, e)
				if pending.Broker.Lease.Started {
					t.Fatal("took over despite controller heartbeat")
				}
				expired := time.Now().Add(-601 * time.Second)
				beat := filepath.Join(pair.folder(w.ID), "controller.beat")
				wfCheck(t, os.Chtimes(beat, expired, expired))
				fixturePrincipal(t, 3, "reviewer")
				_, e = pair.tick()
				wfCheck(t, e)
				pending, e = pair.read(w.ID)
				wfCheck(t, e)
				if pending.Phase != "final_pending" || pending.Broker.Lease.Started || !strings.Contains(pending.Reason, "独立终审账号") {
					t.Fatal("did not wait for an independent login")
				}
				fixturePrincipal(t, 3, "final")
				pending.Next = 0
				wfCheck(t, pair.save(pending))
			}
			if mode == "reconnect" {
				setJointDefault(t, 3)
				localWaitResource = func() string { return memoryWarningWait }
				wfCheck(t, local.runJointFinal(w.ID))
				wfCheck(t, workflowRefresh(w.ID))
				pending, err := local.read(w.ID)
				wfCheck(t, err)
				if !pending.canAdvanceFinal() || pending.Broker.Lease.Started {
					t.Fatal("lost local resource wait or premature claim")
				}
				old := jointImmediateWait
				jointImmediateWait = func() string { return "" }
				t.Cleanup(func() { jointImmediateWait = old })
				controlTest(t, w.ID, "advance")
				wfCheck(t, local.runJointFinal(w.ID))
			} else {
				_, e = pair.tick()
				wfCheck(t, e)
				_, e = pair.tick()
				wfCheck(t, e)
			}
			remote, e = pair.read(w.ID)
			wfCheck(t, e)
			if !remote.jointApproved() {
				t.Fatalf("missing authoritative decision: %s %s", remote.Phase, remote.Reason)
			}
			wfCheck(t, workflowRefresh(w.ID))
			wfCheck(t, workflowRefresh(w.ID))
			cur, e := local.read(w.ID)
			wfCheck(t, e)
			if !cur.jointApproved() || cur.Final.Files["api"] != 1 || cur.Final.Files["client"] != 1 {
				t.Fatal("missing synchronized approval")
			}
			if mode == "reconnect" && cur.Broker.Lease.Owner != "controller" || mode != "reconnect" && cur.Broker.Lease.Owner != "runner" {
				t.Fatal("wrong owner")
			}
			if data, e := os.ReadFile(filepath.Join(homeDir(), "final-count")); e != nil || string(data) != "final\n" {
				t.Fatal("review did not execute exactly once")
			}
			if strings.Contains(mustJSON(workflowView(cur)), cur.Broker.Actor) {
				t.Fatal("identity leaked")
			}
			if text, err := pair.fleetFinals([]string{w.ID}); err != nil || !strings.Contains(text, "passed") || strings.Contains(text, remote.Broker.Lease.Nonce) {
				t.Fatal("invalid scheduler summary")
			}
			if mode != "reconnect" && cur.Final.Account != 3 {
				t.Fatal("scheduler chose wrong independent account")
			}
			if e := remote.finishBrokerReview(&jointReport{Nonce: remote.Broker.Lease.Nonce, SHA: remote.SHA, Sum: remote.Checksum, Seq: remote.JointSeq}, remote.Broker.Lease.Owner); e == nil {
				t.Fatal("terminal receipt replayed")
			}
			controlTest(t, w.ID, "receive")
			wfCheck(t, workflowRefresh(w.ID))
			received, e := local.read(w.ID)
			wfCheck(t, e)
			if !received.Imported || len(received.Final.Branches) != 2 {
				t.Fatal("lost local receive after remote refresh")
			}
			for _, r := range []string{"api", "client"} {
				content, e := os.ReadFile(filepath.Join(dir, r, "version"))
				wfCheck(t, e)
				if string(content) != "1\n" {
					t.Fatal("original branch changed")
				}
			}
			controlTest(t, w.ID, "delete")
			if _, e := pair.read(w.ID); e == nil {
				t.Fatal("scheduler left task after deletion")
			}
		})
	}
}

package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Only the controller's existing encrypted workflow row contains the private
// key. The machine that schedules a wave needs only the recipient public key.
// No login, keychain access, or long-lived worker secret is required.
func (w *workflow) initConsole() error {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	w.ConsoleKey = hex.EncodeToString(k.PublicKey().Bytes())
	w.consoleSecret = hex.EncodeToString(k.Bytes())
	return nil
}

func consoleAEAD(k *ecdh.PrivateKey, peer []byte, id string) (cipher.AEAD, error) {
	p, e := ecdh.X25519().NewPublicKey(peer)
	if e != nil {
		return nil, e
	}
	shared, e := k.ECDH(p)
	if e != nil {
		return nil, e
	}
	defer clear(shared)
	key, e := hkdf.Key(sha256.New, shared, nil, "router/workflow-console/v1/"+id, 32)
	if e != nil {
		return nil, e
	}
	defer clear(key)
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	return cipher.NewGCMWithRandomNonce(block)
}

const (
	consoleFile      = "console.sqlite3"
	consoleKeep      = 4096
	consolePageLimit = 384 << 10
)

var errConsole = errors.New("执行记录暂不可用，请检查节点或稍后重连")

func consoleDB(dir string, write bool) (*sql.DB, error) {
	if owned(dir, os.ModeDir) != nil || existsEntry(filepath.Join(dir, ".deleted")) {
		return nil, errConsole
	}
	file := filepath.Join(dir, consoleFile)
	mode := "ro"
	if write {
		mode = "rw"
		f, e := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e == nil {
			if e = f.Close(); e != nil {
				return nil, e
			}
		} else if !os.IsExist(e) {
			return nil, e
		}
	}
	for _, s := range []string{"", "-journal", "-wal", "-shm"} {
		if (s == "" || existsEntry(file+s)) && owned(file+s, 0) != nil {
			return nil, errConsole
		}
	}
	u := url.URL{Scheme: "file", Path: file, RawQuery: "mode=" + mode + "&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(1500)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if write {
		_, e = db.Exec("PRAGMA journal_mode=DELETE; PRAGMA synchronous=NORMAL; CREATE TABLE IF NOT EXISTS events(seq INTEGER PRIMARY KEY, payload BLOB NOT NULL)")
		if e != nil {
			db.Close()
			return nil, e
		}
	}
	return db, nil
}

type consoleJournal struct {
	mu     sync.Mutex
	db     *sql.DB
	key    cipher.AEAD
	sender []byte
	seq    int64
	failed bool
}

func newConsoleJournal(dir, id, recipient string) (*consoleJournal, error) {
	raw, e := hex.DecodeString(recipient)
	if e != nil || len(raw) != 32 {
		return nil, errConsole
	}
	k, e := ecdh.X25519().GenerateKey(rand.Reader)
	if e != nil {
		return nil, e
	}
	a, e := consoleAEAD(k, raw, id)
	if e != nil {
		return nil, e
	}
	db, e := consoleDB(dir, true)
	if e != nil {
		return nil, e
	}
	j := &consoleJournal{db: db, key: a, sender: k.PublicKey().Bytes()}
	if e = db.QueryRow("SELECT COALESCE(MAX(seq),0) FROM events").Scan(&j.seq); e != nil {
		db.Close()
		return nil, e
	}
	return j, nil
}
func (j *consoleJournal) close() {
	if j != nil {
		j.db.Close()
	}
}

// Writes are serialized per workflow. A failing recorder must never rerun
// a completed model turn or silently change the verification decision.
func (j *consoleJournal) sink(step int, stage, attempt, node string) consoleEmit {
	if j == nil {
		return nil
	}
	return func(event M) {
		clean := consoleCleanEvent(event)
		if clean == nil {
			return
		}
		clean["at"], clean["step"], clean["stage"], clean["attempt"] = time.Now().Unix(), step, stage, attempt
		if node != "" {
			clean["node"] = node
		}
		j.append(clean)
	}
}
func (j *consoleJournal) append(v M) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failed {
		return
	}
	j.seq++
	data, e := json.Marshal(v)
	if e != nil || len(data) > 64<<10 {
		j.failed = true
		return
	}
	box := j.key.Seal(nil, nil, data, fmt.Append(nil, j.seq))
	blob := append(append([]byte(nil), j.sender...), box...)
	_, e = j.db.Exec("INSERT INTO events(seq,payload) VALUES(?,?)", j.seq, blob)
	if e == nil && j.seq > consoleKeep {
		_, e = j.db.Exec("DELETE FROM events WHERE seq<=?", j.seq-consoleKeep)
	}
	j.failed = e != nil
}

type consoleRecord struct {
	Seq     int64
	Payload []byte
}
type consolePage struct {
	Records []consoleRecord
	More    bool
	Done    bool
	Lost    bool
}

func readConsolePage(dir string, after int64, done, lost bool) (consolePage, error) {
	out := consolePage{Done: done, Lost: lost}
	if !existsEntry(filepath.Join(dir, consoleFile)) {
		return out, nil
	}
	db, e := consoleDB(dir, false)
	if e != nil {
		return out, e
	}
	defer db.Close()
	rows, e := db.Query("SELECT seq,payload FROM events WHERE seq>? ORDER BY seq LIMIT 257", after)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var r consoleRecord
		if e = rows.Scan(&r.Seq, &r.Payload); e != nil {
			return out, e
		}
		if len(r.Payload) > 65<<10 {
			return out, errConsole
		}
		total += len(r.Payload)
		if total > consolePageLimit || len(out.Records) == 256 {
			out.More = true
			break
		}
		out.Records = append(out.Records, r)
	}
	return out, rows.Err()
}

func (w *workflow) consolePage(after int64) (consolePage, error) {
	dir := (workflowStore{}).folder(w.ID)
	if w.Spec.Executor != "fleet" || w.Withdrawn || w.ConsoleKey == "" {
		return readConsolePage(dir, after, !w.active(), w.ConsoleLost)
	}
	b, e := workflowBinding(w.Spec)
	if e != nil || b != w.Binding {
		return consolePage{}, errConsole
	}
	_, raw, e := fleetRemote("workflow-console", M{"id": w.ID, "identity": w.identity(), "after": after}, nil)
	var p consolePage
	if e != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &p) != nil || len(p.Records) > 256 || p.More && len(p.Records) == 0 {
		return p, errConsole
	}
	if w.Spec.Joint {
		local, err := readConsolePage(dir, after, false, false)
		if err != nil {
			return p, err
		}
		p.Done = !w.active() && w.Phase != "final_pending" && w.Phase != "final_running"
		p.Lost = p.Lost || local.Lost
		p.More = p.More || local.More
		// The two writers hand off a high-water mark on approval and return.
		// Read only a sorted prefix so pagination cannot skip intervening events.
		a, b := p.Records, local.Records
		p.Records = nil
		bytes := 0
		for len(a)+len(b) > 0 {
			q := &a
			if len(a) == 0 || len(b) > 0 && b[0].Seq < a[0].Seq {
				q = &b
			}
			r := (*q)[0]
			bytes += len(r.Payload)
			if bytes > consolePageLimit || len(p.Records) == 256 {
				p.More = true
				break
			}
			p.Records = append(p.Records, r)
			*q = (*q)[1:]
		}
	}
	return p, nil
}

func openConsolePage(id, secret string, p consolePage, after int64) (M, error) {
	entries := make([]M, 0, len(p.Records))
	truncated := p.Lost
	var k *ecdh.PrivateKey
	if len(p.Records) > 0 {
		raw, e := hex.DecodeString(secret)
		if e != nil {
			return nil, errConsole
		}
		k, e = ecdh.X25519().NewPrivateKey(raw)
		clear(raw)
		if e != nil {
			return nil, errConsole
		}
	}
	for _, r := range p.Records {
		if r.Seq <= after || r.Seq > 1<<53-1 || len(r.Payload) < 60 || len(r.Payload) > 65<<10 {
			return nil, errConsole
		}
		a, e := consoleAEAD(k, r.Payload[:32], id)
		if e != nil {
			return nil, errConsole
		}
		plain, e := a.Open(nil, nil, r.Payload[32:], fmt.Append(nil, r.Seq))
		if e != nil {
			return nil, errConsole
		}
		var v M
		if json.Unmarshal(plain, &v) != nil || v == nil {
			return nil, errConsole
		}
		clean := consoleCleanEvent(v)
		if clean == nil {
			return nil, errConsole
		}
		for _, field := range []string{"at", "step", "stage", "attempt", "node"} {
			if x, ok := v[field]; ok {
				clean[field] = x
			}
		}
		if r.Seq != after+1 {
			truncated = true
		}
		clean["seq"] = r.Seq
		after = r.Seq
		entries = append(entries, clean)
	}
	return M{"entries": entries, "after": after, "truncated": truncated, "done": p.Done && !p.More}, nil
}

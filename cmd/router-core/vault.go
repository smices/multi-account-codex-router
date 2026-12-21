package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Only the local login session retains the derived key. No key export command.
type unlockRequest struct {
	Password    string
	Salt, Check []byte
	Create      bool
}

var errLocked = errors.New("密码错误或加密存储不可用")

func unlock(req unlockRequest) (cipher.AEAD, []byte, error) {
	if len(req.Salt) != 32 || utf8.RuneCountInString(req.Password) < 6 {
		return nil, nil, errLocked
	}
	raw, err := pbkdf2.Key(sha256.New, req.Password, req.Salt, 600000, 32)
	if err != nil {
		return nil, nil, errLocked
	}
	defer clear(raw)
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, nil, errLocked
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, nil, errLocked
	}
	aad := []byte("router/v1/check")
	if req.Create && len(req.Check) == 0 {
		return a, a.Seal(nil, nil, nil, aad), nil
	}
	if _, err = a.Open(nil, nil, req.Check, aad); err != nil {
		return nil, nil, errLocked
	}
	return a, req.Check, nil
}

type vaultRequest struct {
	Op, ID string
	Data   []byte
}

func processVault(a cipher.AEAD, req vaultRequest) ([]byte, error) {
	aad := []byte("router/v1/record/" + req.ID)
	switch req.Op {
	case "seal":
		return a.Seal(nil, nil, req.Data, aad), nil
	case "open":
		return a.Open(nil, nil, req.Data, aad)
	default:
		return nil, errLocked
	}
}

func serveVault(a cipher.AEAD, c net.Conn) bool {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	var req vaultRequest
	if json.NewDecoder(io.LimitReader(c, 64<<20)).Decode(&req) != nil {
		return false
	}
	if req.Op == "lock" {
		_ = json.NewEncoder(c).Encode(true)
		return true
	}
	result, e := processVault(a, req)
	if e == nil {
		_ = json.NewEncoder(c).Encode(result)
	}
	return false
}

func startVault() (cipher.AEAD, []byte, error) {
	var req unlockRequest
	if json.NewDecoder(io.LimitReader(os.Stdin, 65536)).Decode(&req) != nil {
		return nil, nil, errLocked
	}
	return unlock(req)
}

// Bind the shared unlock to the GUI login, not to any individual terminal.
func watchLogout() {
	if runtime.GOOS != "darwin" {
		return
	}
	out, err := exec.Command("/usr/bin/pgrep", "-u", strconv.Itoa(os.Getuid()), "-x", "loginwindow").Output()
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return
	}
	for {
		time.Sleep(2 * time.Second)
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			os.Exit(0)
		}
	}
}

func vaultAgent() error {
	// The caller provides a private working directory and serializes starts.
	syscall.Umask(0077)
	_ = syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{})
	a, proof, e := startVault()
	_ = os.Stdin.Close()
	if e != nil {
		return e
	}
	ln, e := net.Listen("unix", ".vault.sock")
	if e != nil {
		return errLocked
	}
	defer ln.Close()
	go watchLogout()
	if json.NewEncoder(os.Stdout).Encode(proof) != nil {
		return errLocked
	}
	_ = os.Stdout.Close()
	for {
		c, e := ln.Accept()
		if e != nil {
			return errLocked
		}
		if serveVault(a, c) {
			return nil
		}
	}
}

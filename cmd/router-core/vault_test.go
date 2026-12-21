package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"testing"
)

func TestVaultReplayAndAuthentication(t *testing.T) {
	seed := make([]byte, 64)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	req := unlockRequest{Password: hex.EncodeToString(seed[:32]), Salt: seed[32:], Create: true}
	key, proof, err := unlock(req)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("fixture")
	m := vaultRequest{Op: "seal", ID: "first", Data: plain}
	first, err := processVault(key, m)
	if err != nil {
		t.Fatal(err)
	}
	second, err := processVault(key, m)
	if err != nil || bytes.Equal(first, second) {
		t.Fatal("expected fresh nonce")
	}
	req.Create = false
	req.Check = proof
	recovered, _, err := unlock(req)
	if err != nil {
		t.Fatal(err)
	}
	m.Op = "open"
	m.Data = first
	if got, err := processVault(recovered, m); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("failed roundtrip")
	}
	m.ID = "other"
	if _, err := processVault(key, m); err == nil {
		t.Fatal("accepted swapped record")
	}
	m.ID = "first"
	first[0] ^= 1
	if _, err := processVault(key, m); err == nil {
		t.Fatal("accepted corrupt record")
	}
	req.Password += "!"
	if _, _, err := unlock(req); err == nil {
		t.Fatal("accepted wrong password")
	}
}

package crypto

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"
)

func generate(t *testing.T) *GeneratedKey {
	t.Helper()
	key, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func codec(t *testing.T, recipients []string, ids ...age.Identity) Codec {
	t.Helper()
	c, err := NewAgeCodec(recipients, ids)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMultiRecipient(t *testing.T) {
	a, b, stranger := generate(t), generate(t), generate(t)
	writer := codec(t, []string{a.PublicKey, b.PublicKey})
	for _, plain := range [][]byte{nil, bytes.Repeat([]byte{0, 1, 255}, 50000)} {
		encrypted, err := writer.Encode(plain)
		if err != nil || !bytes.HasPrefix(encrypted, []byte("age-encryption.org/v1\n")) {
			t.Fatalf("encrypt: %v", err)
		}
		for _, key := range []*GeneratedKey{a, b} {
			got, err := codec(t, nil, key.Identity).Decode(encrypted)
			if err != nil || !bytes.Equal(plain, got) {
				t.Fatalf("round trip: %v", err)
			}
		}
		for _, reader := range []Codec{writer, PlaintextCodec{}} {
			if _, err := reader.Decode(encrypted); !errors.Is(err, ErrIdentityNotFound) {
				t.Fatalf("missing identity: %v", err)
			}
		}
		if _, err := codec(t, nil, stranger.Identity).Decode(encrypted); !errors.Is(err, ErrDecryptFailed) {
			t.Fatalf("unauthorized: %v", err)
		}
		for _, bad := range [][]byte{encrypted[:len(encrypted)-1], []byte(AgeHeaderPrefix)} {
			if got, err := codec(t, nil, a.Identity).Decode(bad); got != nil || !errors.Is(err, ErrDecryptFailed) {
				t.Fatalf("corrupt payload: %v", err)
			}
		}
	}
	if _, err := codec(t, nil).Encode(nil); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("no recipients: %v", err)
	}
}

func TestPlaintextCopies(t *testing.T) {
	for _, op := range []func([]byte) ([]byte, error){PlaintextCodec{}.Encode, PlaintextCodec{}.Decode, codec(t, nil).Decode} {
		for _, plain := range []string{"", "{}", strings.TrimSuffix(AgeHeaderPrefix, "\n"), "x" + AgeHeaderPrefix} {
			input := []byte(plain)
			got, err := op(input)
			if err != nil || string(got) != plain {
				t.Fatalf("plaintext: %v", err)
			}
			if len(got) > 0 {
				got[0]++
			}
			if string(input) != plain {
				t.Fatal("plaintext aliases input")
			}
		}
	}
}

func TestKeyParsing(t *testing.T) {
	key := generate(t)
	if err := ValidateRecipient(" " + key.PublicKey + "\n"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", key.PrivateKey, "age1invalid"} {
		if ValidateRecipient(bad) == nil {
			t.Fatal("accepted invalid recipient")
		}
		if _, err := NewAgeCodec([]string{key.PublicKey, bad}, nil); err == nil {
			t.Fatal("accepted invalid recipient list")
		}
	}
	if _, err := ParseIdentities(key.PublicKey); err == nil {
		t.Fatal("accepted public identity")
	}
	if _, ok := PublicKeyFromIdentity(nil); ok {
		t.Fatal("accepted nil identity")
	}
}

func TestIdentityFile(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config", "lamel", "identity.txt")
	if DefaultIdentityPath(home) != path {
		t.Fatal("incorrect identity path")
	}
	a, b := generate(t), generate(t)
	if err := SaveIdentityFile(path, a, false); err != nil {
		t.Fatal(err)
	}
	if err := SaveIdentityFile(path, b, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("exclusive save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != a.PrivateKey+"\n" {
		t.Fatal("incorrect saved identity")
	}
	if runtime.GOOS != "windows" {
		for p, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
			info, err := os.Stat(p)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatal("incorrect permissions")
			}
		}
	}
	if err := SaveIdentityFile(path, b, true); err != nil {
		t.Fatal(err)
	}
	pub, err := PublicKeyFromIdentityFile(path)
	if err != nil || pub != b.PublicKey {
		t.Fatalf("overwritten key: %v", err)
	}
	pq, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ raw, want string }{
		{"# generated\n" + pq.String() + "\n" + a.PrivateKey + "\n" + b.PrivateKey, a.PublicKey},
		{pq.String(), ""}, {"invalid", ""},
	} {
		if err := os.WriteFile(path, []byte(tc.raw), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := PublicKeyFromIdentityFile(path)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatal("unexpected file lookup result")
		}
	}
}

func TestLookupPrecedence(t *testing.T) {
	home := t.TempDir()
	opts := IdentityLookupOptions{HomeDir: home}
	ids, source, err := LoadIdentities(opts)
	if err != nil || ids != nil || source != "" {
		t.Fatal("unexpected identity for empty home")
	}
	check := func(ids []age.Identity, source string, err error, wantSource string, key *GeneratedKey) {
		t.Helper()
		if err != nil || source != wantSource || len(ids) != 1 {
			t.Fatalf("lookup %q: %v", source, err)
		}
		pub, ok := PublicKeyFromIdentity(ids[0])
		if !ok || pub != key.PublicKey {
			t.Fatal("incorrect identity")
		}
	}
	for i, path := range []string{DefaultIdentityPath(home), filepath.Join(home, "configured"), filepath.Join(home, "env")} {
		key := generate(t)
		if err := SaveIdentityFile(path, key, false); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 1:
			opts.ConfigKeyFile = "~/configured"
		case 2:
			opts.EnvKeyFile = path
		}
		ids, source, err := LoadIdentities(opts)
		check(ids, source, err, "file:"+path, key)
		if i == 1 {
			opts.ConfigKeyFile = `~\configured`
			ids, source, err = LoadIdentities(opts)
			check(ids, source, err, "file:"+path, key)
		}
	}
	key := generate(t)
	t.Setenv("LAMEL_AGE_KEY", key.PrivateKey)
	t.Setenv("LAMEL_AGE_KEY_FILE", opts.EnvKeyFile)
	ids, source, err = LoadIdentitiesFromEnv(opts.ConfigKeyFile, home)
	check(ids, source, err, "env:LAMEL_AGE_KEY", key)
	t.Setenv("LAMEL_AGE_KEY", "")
	ids, source, err = LoadIdentitiesFromEnv(opts.ConfigKeyFile, home)
	if err != nil || len(ids) != 1 || source != "file:"+opts.EnvKeyFile {
		t.Fatal("environment file ignored")
	}
}

func TestInvalidLookup(t *testing.T) {
	home := t.TempDir()
	if err := SaveIdentityFile(DefaultIdentityPath(home), generate(t), false); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(home, "bad")
	if err := os.WriteFile(bad, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []IdentityLookupOptions{{EnvKey: "invalid"}, {EnvKeyFile: bad}, {ConfigKeyFile: bad}, {EnvKeyFile: bad + "missing"}, {ConfigKeyFile: bad + "missing"}} {
		opts.HomeDir = home
		if _, _, err := LoadIdentities(opts); err == nil {
			t.Fatal("ignored invalid explicit source")
		}
	}
}

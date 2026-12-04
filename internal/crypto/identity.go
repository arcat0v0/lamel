package crypto

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
)

type GeneratedKey struct {
	PublicKey  string
	PrivateKey string
	Identity   *age.X25519Identity
}

func GenerateIdentity() (*GeneratedKey, error) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, err
	}
	return &GeneratedKey{PublicKey: id.Recipient().String(), PrivateKey: id.String(), Identity: id}, nil
}

func ValidateRecipient(pubKey string) error {
	if _, err := age.ParseX25519Recipient(strings.TrimSpace(pubKey)); err != nil {
		return errors.New("invalid X25519 recipient")
	}
	return nil
}

func ParseIdentities(raw string) ([]age.Identity, error) {
	return age.ParseIdentities(strings.NewReader(raw))
}

func DefaultIdentityPath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "lamel", "identity.txt")
}

func SaveIdentityFile(path string, key *GeneratedKey, overwrite bool) error {
	if key == nil {
		return errors.New("missing generated identity")
	}
	if _, err := age.ParseX25519Identity(key.PrivateKey); err != nil {
		return errors.New("invalid X25519 identity")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	var file *os.File
	var err error
	if overwrite {
		file, err = os.CreateTemp(dir, ".identity-*")
	} else {
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	}
	if err != nil {
		return err
	}
	if overwrite {
		defer os.Remove(file.Name())
	}
	_, writeErr := file.WriteString(key.PrivateKey + "\n")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		if !overwrite {
			os.Remove(path)
		}
		return err
	}
	if overwrite {
		return os.Rename(file.Name(), path)
	}
	return nil
}

type IdentityLookupOptions struct {
	EnvKey        string
	EnvKeyFile    string
	ConfigKeyFile string
	HomeDir       string
}

func readIdentityFile(path string) ([]age.Identity, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	ids, err := age.ParseIdentities(file)
	if err != nil {
		return nil, fmt.Errorf("parse identity file %q: %w", path, err)
	}
	return ids, nil
}

func LoadIdentities(opts IdentityLookupOptions) ([]age.Identity, string, error) {
	if opts.EnvKey != "" {
		ids, err := ParseIdentities(opts.EnvKey)
		if err != nil {
			return nil, "", fmt.Errorf("parse LAMEL_AGE_KEY: %w", err)
		}
		return ids, "env:LAMEL_AGE_KEY", nil
	}
	path := opts.EnvKeyFile
	if path == "" {
		path = opts.ConfigKeyFile
		if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
			if opts.HomeDir == "" {
				return nil, "", errors.New("home directory required for configured identity path")
			}
			path = filepath.Join(opts.HomeDir, path[2:])
		}
	}
	useDefault := path == ""
	if useDefault {
		if opts.HomeDir == "" {
			return nil, "", nil
		}
		path = DefaultIdentityPath(opts.HomeDir)
	}
	ids, err := readIdentityFile(path)
	if err != nil {
		if useDefault && errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", err
	}
	return ids, "file:" + path, nil
}

func LoadIdentitiesFromEnv(configKeyFile, homeDir string) ([]age.Identity, string, error) {
	return LoadIdentities(IdentityLookupOptions{
		EnvKey:        os.Getenv("LAMEL_AGE_KEY"),
		EnvKeyFile:    os.Getenv("LAMEL_AGE_KEY_FILE"),
		ConfigKeyFile: configKeyFile,
		HomeDir:       homeDir,
	})
}

func PublicKeyFromIdentity(id age.Identity) (string, bool) {
	key, ok := id.(*age.X25519Identity)
	if !ok || key == nil {
		return "", false
	}
	return key.Recipient().String(), true
}

func PublicKeyFromIdentityFile(path string) (string, error) {
	ids, err := readIdentityFile(path)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if pub, ok := PublicKeyFromIdentity(id); ok {
			return pub, nil
		}
	}
	return "", fmt.Errorf("no X25519 identity in %q", path)
}

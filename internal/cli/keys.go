package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/arcat0v0/lamel/internal/config"
	"github.com/arcat0v0/lamel/internal/crypto"
)

func generate(path string, force bool) (string, error) {
	key, err := crypto.GenerateIdentity()
	if err != nil {
		return "", err
	}
	if err := crypto.SaveIdentityFile(path, key, force); err != nil {
		return "", err
	}
	return key.PublicKey, nil
}

func (a *App) identityPath(ctx context.Context, store *config.Store) (string, error) {
	path, ok, err := store.IdentityFile(ctx)
	if err != nil {
		return "", err
	}
	if ok {
		return filepath.Abs(a.path(path))
	}
	if a.homeDir == "" {
		return "", errors.New("home directory unavailable for identity file")
	}
	return filepath.Abs(crypto.DefaultIdentityPath(a.homeDir))
}

func (a *App) localPublic(ctx context.Context, store *config.Store) (string, string, error) {
	path, _, err := store.IdentityFile(ctx)
	if err != nil {
		return "", "", err
	}
	if path != "" {
		path = a.path(path)
	}
	ids, source, err := crypto.LoadIdentitiesFromEnv(path, a.homeDir)
	if err != nil {
		return "", "", err
	}
	for _, id := range ids {
		if pub, ok := crypto.PublicKeyFromIdentity(id); ok {
			return pub, source, nil
		}
	}
	return "", source, nil
}

func (a *App) initRepo(ctx context.Context, args []string) error {
	f := options("init")
	encrypt := f.Bool("encrypt", false, "enable encryption")
	gen := f.Bool("generate-key", false, "generate or reuse identity")
	remote := f.String("remote", "origin", "remote")
	var recipients []string
	f.Func("recipient", "age public key", func(v string) error {
		if err := crypto.ValidateRecipient(v); err != nil {
			return err
		}
		recipients = append(recipients, v)
		return nil
	})
	if err := f.parse(args, 0); err != nil {
		return err
	}
	r := a.repo()
	if _, err := r.TopLevel(ctx); err != nil {
		return err
	}
	s := a.services(r)
	cfg, _, err := s.cfg.Load(ctx)
	if err != nil {
		return err
	}
	if *gen {
		path, err := a.identityPath(ctx, s.cfg)
		if err != nil {
			return err
		}
		pub, err := crypto.PublicKeyFromIdentityFile(path)
		if errors.Is(err, os.ErrNotExist) {
			pub, err = generate(path, false)
		}
		if err != nil {
			return err
		}
		if err := s.cfg.SetIdentityFile(ctx, path); err != nil {
			return err
		}
		recipients = append(recipients, pub)
	}
	for _, pub := range recipients {
		if !slices.Contains(cfg.RecipientKeys(), pub) {
			cfg.AddRecipient(pub, "")
		}
	}
	if *encrypt {
		if len(cfg.Recipients) == 0 {
			pub, _, err := a.localPublic(ctx, s.cfg)
			if err != nil {
				return err
			}
			if pub == "" {
				return errors.New("encryption requires --generate-key or --recipient")
			}
			cfg.AddRecipient(pub, "")
		}
		cfg.Encryption = config.EncryptionAge
	}
	if *encrypt || len(recipients) > 0 {
		if err := s.cfg.Save(ctx, cfg); err != nil {
			return err
		}
	}
	exists, err := r.RemoteExists(ctx, *remote)
	if err != nil {
		return err
	}
	if exists {
		if err := s.cfg.EnsureFetchRefspecs(ctx, *remote); err != nil {
			return err
		}
	}
	hooks, err := s.hooks.Install(ctx, a.executable)
	if err != nil {
		return err
	}
	if err := s.cfg.SetEnabled(ctx, true); err != nil {
		return err
	}
	if *f.json {
		return a.output(map[string]any{"encryption": cfg.Encryption, "recipients": len(cfg.Recipients), "hooks": hooks, "refspecs": exists})
	}
	fmt.Fprintf(a.stdout, "Enabled lamel, encryption %s, %d recipients, fetch refspecs configured: %t\n", cfg.Encryption, len(cfg.Recipients), exists)
	for _, h := range hooks {
		fmt.Fprintln(a.stdout, h.Hook, h.Action, h.Path)
	}
	return nil
}

func (a *App) keys(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usage("keys requires init, add, remove or list")
	}
	switch args[0] {
	case "init":
		return a.keysInit(ctx, args[1:])
	case "add", "remove":
		return a.keysChange(ctx, args[0], args[1:])
	case "list":
		return a.keysList(ctx, args[1:])
	default:
		return usage("unknown keys command %q", args[0])
	}
}

func (a *App) keysInit(ctx context.Context, args []string) error {
	f := options("keys init")
	file := f.String("file", "", "identity file")
	label := f.String("label", "", "recipient label")
	force := f.Bool("force", false, "replace identity")
	encrypt := f.Bool("encrypt", false, "enable encryption")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	path := a.path(*file)
	if *file == "" {
		if a.homeDir == "" {
			return errors.New("home directory unavailable for identity file")
		}
		path = crypto.DefaultIdentityPath(a.homeDir)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	r := a.repo()
	_, repoErr := r.TopLevel(ctx)
	store := config.NewStore(r)
	var cfg config.RepoConfig
	if repoErr == nil {
		cfg, _, err = store.Load(ctx)
		if err != nil {
			return err
		}
	}
	pub, err := generate(path, *force)
	if err != nil {
		return err
	}
	if repoErr == nil {
		cfg.AddRecipient(pub, *label)
		if *encrypt {
			cfg.Encryption = config.EncryptionAge
		}
		if err := store.Save(ctx, cfg); err != nil {
			return err
		}
		if err := store.SetIdentityFile(ctx, path); err != nil {
			return err
		}
	}
	if *f.json {
		return a.output(map[string]string{"public_key": pub, "identity_file": path})
	}
	fmt.Fprintln(a.stdout, pub, path)
	return nil
}

func (a *App) keysChange(ctx context.Context, action string, args []string) error {
	f := options("keys " + action)
	noRotation := f.Bool("no-reencrypt", false, "skip note rotation")
	var label string
	var encrypt, disable bool
	if action == "add" {
		f.StringVar(&label, "label", "", "recipient label")
		f.BoolVar(&encrypt, "encrypt", false, "enable encryption")
	} else {
		f.BoolVar(&disable, "disable-encryption", false, "allow removing last recipient")
	}
	if err := f.parse(args, 1); err != nil {
		return err
	}
	key := f.Arg(0)
	if err := crypto.ValidateRecipient(key); err != nil {
		return usageError{err}
	}
	s := a.services(a.repo())
	cfg, _, err := s.cfg.Load(ctx)
	if err != nil {
		return err
	}
	if action == "add" {
		cfg.AddRecipient(key, label)
		if encrypt {
			cfg.Encryption = config.EncryptionAge
		}
	} else {
		if !cfg.RemoveRecipient(key) {
			return errors.New("recipient not found")
		}
		if len(cfg.Recipients) == 0 && cfg.Encryption == config.EncryptionAge {
			if !disable {
				return errors.New("cannot remove the last recipient while encryption is enabled; use --disable-encryption")
			}
			cfg.Encryption = config.EncryptionNone
		}
	}
	if err := s.cfg.Save(ctx, cfg); err != nil {
		return err
	}
	count := 0
	if !*noRotation && (action == "remove" || cfg.Encryption == config.EncryptionAge) {
		count, err = s.notes.ReencryptAll(ctx)
		if err != nil {
			return fmt.Errorf("recipient configuration saved, note rotation failed: %w", err)
		}
	}
	if *f.json {
		return a.output(map[string]any{"encryption": cfg.Encryption, "recipients": cfg.Recipients, "notes_rotated": count})
	}
	fmt.Fprintf(a.stdout, "Encryption %s, %d recipients, %d notes rotated\n", cfg.Encryption, len(cfg.Recipients), count)
	return nil
}

func (a *App) keysList(ctx context.Context, args []string) error {
	f := options("keys list")
	if err := f.parse(args, 0); err != nil {
		return err
	}
	store := config.NewStore(a.repo())
	cfg, _, err := store.Load(ctx)
	if err != nil {
		return err
	}
	key, source, err := a.localPublic(ctx, store)
	if err != nil {
		return err
	}
	if *f.json {
		return a.output(map[string]any{"encryption": cfg.Encryption, "recipients": cfg.Recipients, "public_key": key, "identity_source": source})
	}
	fmt.Fprintln(a.stdout, "Encryption", cfg.Encryption)
	for _, r := range cfg.Recipients {
		fmt.Fprintln(a.stdout, r.Key, r.Label)
	}
	if key != "" {
		fmt.Fprintln(a.stdout, "Local identity", key, source)
	}
	return nil
}

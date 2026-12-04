package crypto

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"filippo.io/age"
)

const AgeHeaderPrefix = "age-encryption.org/v1\n"

var (
	ErrNoRecipients     = errors.New("no age recipients configured")
	ErrIdentityNotFound = errors.New("age identity not found")
	ErrDecryptFailed    = errors.New("failed to decrypt age payload")
)

type Codec interface {
	Encode(plaintext []byte) ([]byte, error)
	Decode(payload []byte) ([]byte, error)
}

func IsAgeEncrypted(payload []byte) bool {
	return bytes.HasPrefix(payload, []byte(AgeHeaderPrefix))
}

type PlaintextCodec struct{}

func (PlaintextCodec) Encode(plaintext []byte) ([]byte, error) {
	return bytes.Clone(plaintext), nil
}

func (PlaintextCodec) Decode(payload []byte) ([]byte, error) {
	if IsAgeEncrypted(payload) {
		return nil, ErrIdentityNotFound
	}
	return bytes.Clone(payload), nil
}

type AgeCodec struct {
	recipients []age.Recipient
	identities []age.Identity
}

func NewAgeCodec(recipientKeys []string, identities []age.Identity) (*AgeCodec, error) {
	c := &AgeCodec{identities: slices.Clone(identities)}
	for i, key := range recipientKeys {
		recipient, err := age.ParseX25519Recipient(key)
		if err != nil {
			return nil, fmt.Errorf("invalid X25519 recipient at index %d", i)
		}
		c.recipients = append(c.recipients, recipient)
	}
	return c, nil
}

func (c *AgeCodec) Encode(plaintext []byte) ([]byte, error) {
	if len(c.recipients) == 0 {
		return nil, ErrNoRecipients
	}
	var buf bytes.Buffer
	writer, err := age.Encrypt(&buf, c.recipients...)
	if err != nil {
		return nil, err
	}
	if _, err := writer.Write(plaintext); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c *AgeCodec) Decode(payload []byte) ([]byte, error) {
	if !IsAgeEncrypted(payload) {
		return bytes.Clone(payload), nil
	}
	if len(c.identities) == 0 {
		return nil, ErrIdentityNotFound
	}
	reader, err := age.Decrypt(bytes.NewReader(payload), c.identities...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecryptFailed, err)
	}
	plaintext, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDecryptFailed, err)
	}
	return plaintext, nil
}

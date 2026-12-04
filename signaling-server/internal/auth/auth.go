package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"yuancheng/v1/signaling-server/internal/store"
)

type Service struct {
	store  *store.Store
	secret []byte
}

type TokenClaims struct {
	Username string `json:"u"`
	IssuedAt int64  `json:"iat"`
	Expires  int64  `json:"exp"`
}

func NewService(st *store.Store, tokenSecret string) *Service {
	sec := []byte(tokenSecret)
	if len(sec) == 0 {
		sec = make([]byte, 32)
		_, _ = rand.Read(sec)
	}
	return &Service{store: st, secret: sec}
}

// EnsureOwner initializes or updates the default owner account.
func (s *Service) EnsureOwner(username, password string) error {
	if len(username) < 2 || len(password) < 6 {
		return errors.New("owner username >=2 chars and password >=6 chars required")
	}
	existing, err := s.store.GetUser(username)
	if err != nil {
		return err
	}
	if existing != nil {
		return nil
	}
	hash := HashSecret(password)
	return s.store.UpsertOwner(username, hash)
}

func (s *Service) Register(username, password string) (string, error) {
	u := strings.TrimSpace(username)
	if len(u) < 2 || len(password) < 4 {
		return "", errors.New("用户名至少2位，密码至少4位")
	}
	existing, err := s.store.GetUser(u)
	if err != nil {
		return "", err
	}
	if existing != nil {
		return "", errors.New("用户名已被注册")
	}
	if err := s.store.CreateUser(u, HashSecret(password)); err != nil {
		return "", err
	}
	return s.IssueToken(u, 30*24*time.Hour)
}

func (s *Service) Login(username, password string) (string, error) {
	u := strings.TrimSpace(username)
	acc, err := s.store.GetUser(u)
	if err != nil {
		return "", err
	}
	if acc == nil || !VerifySecret(password, acc.PasswordHash) {
		return "", errors.New("invalid credentials")
	}
	return s.IssueToken(acc.Username, 30*24*time.Hour)
}

func (s *Service) IssueToken(username string, ttl time.Duration) (string, error) {
	now := time.Now().UTC()
	claims := TokenClaims{
		Username: username,
		IssuedAt: now.Unix(),
		Expires:  now.Add(ttl).Unix(),
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	sig := s.sign(payload)
	return payload + "." + sig, nil
}

func (s *Service) VerifyToken(token string) (*TokenClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errors.New("malformed token")
	}
	expected := s.sign(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return nil, errors.New("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	var claims TokenClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, err
	}
	if time.Now().UTC().Unix() > claims.Expires {
		return nil, errors.New("token expired")
	}
	return &claims, nil
}

func (s *Service) sign(payload string) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func HashSecret(plain string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	sum := sha256.Sum256(append(salt, []byte(plain)...))
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(sum[:])
}

func VerifySecret(plain, stored string) bool {
	parts := strings.SplitN(stored, ":", 2)
	if len(parts) != 2 {
		return false
	}
	salt, err := hex.DecodeString(parts[0])
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	sum := sha256.Sum256(append(salt, []byte(plain)...))
	return hmac.Equal(sum[:], expected)
}

func GenerateDeviceSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

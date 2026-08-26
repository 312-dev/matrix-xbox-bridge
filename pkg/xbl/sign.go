// matrix-xbox-bridge - A Matrix-Xbox Live messaging puppeting bridge.
// Copyright (C) 2026 Grayson Adams
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package xbl

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"time"
)

// Xbox auth endpoints that take a ProofKey require every request to carry a
// Signature header proving possession of the matching private key. The policy
// (version 1) hashes the FILETIME, method, path, Authorization header and body,
// NUL-separated, and signs the digest with ECDSA P-256 in IEEE P1363 form.

const (
	signaturePolicyVersion = 1
	signatureMaxBodyBytes  = 8192
	// Windows FILETIME epoch (1601-01-01) expressed in Unix seconds.
	filetimeEpochOffset = 11644473600
)

// SigningKey is the P-256 key pair whose public half is sent as the ProofKey.
type SigningKey struct {
	key *ecdsa.PrivateKey
}

func NewSigningKey() (*SigningKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &SigningKey{key: key}, nil
}

// PEM serialises the private key so it can survive a bridge restart. The
// device token is bound to this key, so losing it means re-registering the
// device.
func (s *SigningKey) PEM() string {
	der, err := x509.MarshalECPrivateKey(s.key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

func ParseSigningKey(pemData string) (*SigningKey, error) {
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return nil, fmt.Errorf("no PEM block in signing key")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return &SigningKey{key: key}, nil
}

// ProofKey is the public key as the JWK the Xbox auth services expect.
func (s *SigningKey) ProofKey() map[string]string {
	enc := base64.RawURLEncoding
	return map[string]string{
		"kty": "EC",
		"crv": "P-256",
		"x":   enc.EncodeToString(padTo32(s.key.PublicKey.X)),
		"y":   enc.EncodeToString(padTo32(s.key.PublicKey.Y)),
		"alg": "ES256",
		"use": "sig",
	}
}

func padTo32(n *big.Int) []byte {
	out := make([]byte, 32)
	n.FillBytes(out)
	return out
}

func filetime(t time.Time) uint64 {
	return uint64(t.Unix()+filetimeEpochOffset) * 10_000_000
}

// Sign produces the Signature header value for one request.
func (s *SigningKey) Sign(method string, u *url.URL, authorization string, body []byte, now time.Time) (string, error) {
	ft := filetime(now)
	if len(body) > signatureMaxBodyBytes {
		body = body[:signatureMaxBodyBytes]
	}
	pathAndQuery := u.EscapedPath()
	if u.RawQuery != "" {
		pathAndQuery += "?" + u.RawQuery
	}

	h := sha256.New()
	var buf [8]byte
	binary.BigEndian.PutUint32(buf[:4], signaturePolicyVersion)
	h.Write(buf[:4])
	h.Write([]byte{0})
	binary.BigEndian.PutUint64(buf[:], ft)
	h.Write(buf[:])
	h.Write([]byte{0})
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(pathAndQuery))
	h.Write([]byte{0})
	h.Write([]byte(authorization))
	h.Write([]byte{0})
	h.Write(body)
	h.Write([]byte{0})

	r, sBig, err := ecdsa.Sign(rand.Reader, s.key, h.Sum(nil))
	if err != nil {
		return "", err
	}

	out := make([]byte, 0, 12+64)
	binary.BigEndian.PutUint32(buf[:4], signaturePolicyVersion)
	out = append(out, buf[:4]...)
	binary.BigEndian.PutUint64(buf[:], ft)
	out = append(out, buf[:]...)
	out = append(out, padTo32(r)...)
	out = append(out, padTo32(sBig)...)
	return base64.StdEncoding.EncodeToString(out), nil
}

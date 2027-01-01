package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// 和节点之间的消息：{"encrypted":true,"data":base64(随机数+密文),"timestamp":…}，AES-256-GCM，密钥是 sha256(节点密钥)。
type envelope struct {
	Encrypted bool   `json:"encrypted"`
	Data      string `json:"data"`
	Timestamp int64  `json:"timestamp"`
}

func aead(secret string) cipher.AEAD {
	k := sha256.Sum256([]byte(secret))
	b, _ := aes.NewCipher(k[:])
	g, _ := cipher.NewGCM(b)
	return g
}

func seal(secret string, plain []byte) []byte {
	g := aead(secret)
	n := make([]byte, g.NonceSize())
	rand.Read(n)
	out, _ := json.Marshal(envelope{true, base64.StdEncoding.EncodeToString(g.Seal(n, n, plain, nil)), time.Now().UnixMilli()})
	return out
}

// unseal 只收加密的消息。能通过解密，才说明对方真的有节点密钥，而不只是在网址里看到过它。
func unseal(secret string, raw []byte) ([]byte, error) {
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(e.Data)
	g := aead(secret)
	if err != nil || !e.Encrypted || len(b) < g.NonceSize() {
		return nil, errors.New("消息没有加密或格式不对")
	}
	return g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
}

package main

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/pbkdf2"
)

const (
	pwdIterations = 310000
	tokenTTL      = 7 * 24 * time.Hour
)

var legacyPwd = regexp.MustCompile(`^[0-9a-f]{32}$`)

func md5hex(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

// 密码存成 p2$迭代次数$盐$哈希，哈希 = PBKDF2-SHA256(md5(密码))。
// 套一层 md5 是因为老库里只有 md5，这样不用任何人改密码就能转换。老的 32 位 md5 也认，登录成功时换成新格式。
func hashPwd(plain string) string {
	salt := make([]byte, 12)
	rand.Read(salt)
	return fmt.Sprintf("p2$%d$%s$%s", pwdIterations, base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(pbkdf2.Key([]byte(md5hex(plain)), salt, pwdIterations, 32, sha256.New)))
}

func checkPwd(plain, stored string) bool {
	if plain == "" {
		return false
	}
	if legacyPwd.MatchString(stored) {
		return subtle.ConstantTimeCompare([]byte(md5hex(plain)), []byte(stored)) == 1
	}
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "p2" {
		return false
	}
	n, err1 := strconv.Atoi(p[1])
	salt, err2 := base64.StdEncoding.DecodeString(p[2])
	want, err3 := base64.StdEncoding.DecodeString(p[3])
	if err1 != nil || err2 != nil || err3 != nil || n < 1 || len(want) != 32 {
		return false
	}
	return subtle.ConstantTimeCompare(pbkdf2.Key([]byte(md5hex(plain)), salt, n, 32, sha256.New), want) == 1
}

var dummyPwd = hashPwd("dummy") // 用户不存在时也算一次，免得从快慢看出用户名是否存在

type claims struct {
	Sub    string `json:"sub"`
	Iat    int64  `json:"iat"`
	Exp    int64  `json:"exp"`
	User   string `json:"user"`
	Name   string `json:"name"`
	RoleID int64  `json:"role_id"`
	PV     string `json:"pv"` // 绑定当前密码，改密码后旧令牌全部失效
}

func (s *Server) sign(msg string) []byte {
	m := hmac.New(sha256.New, []byte(s.jwtSecret))
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func (s *Server) pwdMark(u *User) string {
	return hex.EncodeToString(s.sign(fmt.Sprintf("pv:%d:%s", u.ID, u.Pwd))[:8])
}

func (s *Server) newToken(u *User) string {
	b64 := base64.RawURLEncoding
	t := time.Now()
	p, _ := json.Marshal(claims{strconv.FormatInt(u.ID, 10), t.Unix(), t.Add(tokenTTL).Unix(), u.User, u.User, u.RoleID, s.pwdMark(u)})
	head := b64.EncodeToString([]byte(`{"alg":"HmacSHA256","typ":"JWT"}`)) + "." + b64.EncodeToString(p)
	return head + "." + b64.EncodeToString(s.sign(head))
}

// authenticate 验签之外还核对数据库：账号还在、角色没变、密码没改过。
func (s *Server) authenticate(token string) (*User, string) {
	i := strings.LastIndexByte(token, '.')
	if i < 0 || strings.Count(token, ".") != 2 {
		return nil, ""
	}
	sig, err := base64.RawURLEncoding.DecodeString(token[i+1:])
	if err != nil || !hmac.Equal(sig, s.sign(token[:i])) {
		return nil, ""
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	var c claims
	if err != nil || json.Unmarshal(b, &c) != nil || c.Exp <= time.Now().Unix() {
		return nil, ""
	}
	id, err := strconv.ParseInt(c.Sub, 10, 64)
	if err != nil {
		return nil, ""
	}
	u, err := byID[User](s.db, "user", id)
	if err != nil || u == nil || u.RoleID != c.RoleID || !hmac.Equal([]byte(s.pwdMark(u)), []byte(c.PV)) {
		return nil, ""
	}
	return u, c.User
}

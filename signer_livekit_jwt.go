package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"time"
)

func init() { RegisterSigner(livekitJWTSigner{}) }

type livekitJWTSigner struct{}

func (livekitJWTSigner) Name() string { return "livekit_jwt" }

func (livekitJWTSigner) Sign(_ context.Context, req *http.Request, body []byte, creds map[string]string, _ map[string]any) ([]byte, error) {
	if creds["api_key"] == "" || creds["api_secret"] == "" {
		return nil, fmt.Errorf("LiveKit requires an API key and secret")
	}
	grant := map[string]any{}
	switch path.Base(req.URL.Path) {
	case "ListRooms":
		grant["roomList"] = true
	case "CreateRoom", "DeleteRoom":
		grant["roomCreate"] = true
	default:
		var params struct{ Room string }
		if json.Unmarshal(body, &params) != nil || params.Room == "" {
			return nil, fmt.Errorf("LiveKit requires a room for this operation")
		}
		grant["roomAdmin"], grant["room"] = true, params.Room
	}
	now := time.Now().Unix()
	token, err := signJWT(map[string]any{"alg": "HS256", "typ": "JWT"}, map[string]any{"iss": creds["api_key"], "nbf": now - 5, "exp": now + 60, "video": grant}, func(msg []byte) ([]byte, error) {
		mac := hmac.New(sha256.New, []byte(creds["api_secret"]))
		mac.Write(msg)
		return mac.Sum(nil), nil
	})
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil, nil
}

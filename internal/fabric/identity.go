package fabric

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// Identity is who the provider is signed in as.
type Identity struct {
	ObjectID string
	// Type is "User" or "ServicePrincipal".
	Type string
}

// Caller reads the identity from the access token. The token is not verified
// here: it is our own token and the API verifies it on every call.
func (c *Client) Caller(ctx context.Context) (Identity, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return Identity{}, err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Identity{}, errors.New("the access token is not a JWT, so the caller cannot be identified")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Identity{}, errors.New("the access token payload cannot be decoded, so the caller cannot be identified")
	}
	var claims struct {
		OID   string `json:"oid"`
		IDTyp string `json:"idtyp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil || claims.OID == "" {
		return Identity{}, errors.New("the access token has no oid claim, so the caller cannot be identified")
	}
	id := Identity{ObjectID: strings.ToLower(claims.OID), Type: "User"}
	if claims.IDTyp == "app" {
		id.Type = "ServicePrincipal"
	}
	return id, nil
}

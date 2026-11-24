// Package deezer checks ARL cookies against Deezer's web API, the same way
// godeez authenticates, so a bad cookie is rejected when it is saved rather
// than when a download fails.
package deezer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ErrInvalidARL means Deezer did not accept the cookie.
var ErrInvalidARL = errors.New("the ARL cookie was rejected by Deezer; it is invalid or expired")

type Account struct {
	ID      int64
	Name    string
	Premium bool // needed for FLAC
}

const userDataURL = "https://www.deezer.com/ajax/gw-light.php?method=deezer.getUserData&input=3&api_version=1.0&api_token="

var client = &http.Client{Timeout: 20 * time.Second}

// CheckARL returns the account the cookie belongs to.
//
// Deezer answers a bad cookie with 200 and user ID 0. Premium is derived from
// the offline listening options, as godeez does: it is what gates FLAC.
func CheckARL(ctx context.Context, arl string) (Account, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userDataURL, nil)
	if err != nil {
		return Account{}, err
	}
	req.AddCookie(&http.Cookie{Name: "arl", Value: arl})

	resp, err := client.Do(req)
	if err != nil {
		return Account{}, fmt.Errorf("contact Deezer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Account{}, fmt.Errorf("contact Deezer: unexpected status %s", resp.Status)
	}

	var res struct {
		Results struct {
			User struct {
				ID      int64  `json:"USER_ID"`
				Name    string `json:"BLOG_NAME"`
				Options struct {
					MobileOffline bool `json:"mobile_offline"`
					WebOffline    bool `json:"web_offline"`
				} `json:"OPTIONS"`
			} `json:"USER"`
		} `json:"results"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Account{}, fmt.Errorf("contact Deezer: %w", err)
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return Account{}, fmt.Errorf("contact Deezer: decode user data: %w", err)
	}

	u := res.Results.User
	if u.ID == 0 {
		return Account{}, ErrInvalidARL
	}
	return Account{
		ID:      u.ID,
		Name:    u.Name,
		Premium: u.Options.MobileOffline || u.Options.WebOffline,
	}, nil
}

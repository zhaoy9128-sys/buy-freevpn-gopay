package main

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/encoding/charmap"
)

const cbrDailyRates = "https://www.cbr.ru/scripts/XML_daily_eng.asp"

var checkoutUSDToRUB struct {
	sync.Mutex
	rate         *big.Rat
	refreshAfter time.Time
}

func readUSDToRUB(body io.Reader, now time.Time) (*big.Rat, error) {
	var rates struct {
		Date string `xml:"Date,attr"`
		Rows []struct {
			Code    string `xml:"CharCode"`
			Nominal int64  `xml:"Nominal"`
			Value   string `xml:"Value"`
		} `xml:"Valute"`
	}
	decoder := xml.NewDecoder(io.LimitReader(body, 128<<10))
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		if !strings.EqualFold(charset, "windows-1251") {
			return nil, fmt.Errorf("unexpected exchange rate encoding %q", charset)
		}
		return charmap.Windows1251.NewDecoder().Reader(input), nil
	}
	if err := decoder.Decode(&rates); err != nil {
		return nil, err
	}
	effective, err := time.Parse("02.01.2006", rates.Date)
	if err != nil || effective.Before(now.AddDate(0, 0, -7)) || effective.After(now.AddDate(0, 0, 2)) {
		return nil, errors.New("exchange rate date is invalid or stale")
	}
	for _, row := range rates.Rows {
		if row.Code == "USD" && row.Nominal > 0 {
			value, ok := new(big.Rat).SetString(strings.ReplaceAll(strings.TrimSpace(row.Value), ",", "."))
			if ok && value.Sign() > 0 {
				return value.Quo(value, new(big.Rat).SetInt64(row.Nominal)), nil
			}
		}
	}
	return nil, errors.New("USD exchange rate missing")
}

func usdToRUB(ctx context.Context, client *http.Client, cents int64) (int64, error) {
	checkoutUSDToRUB.Lock()
	defer checkoutUSDToRUB.Unlock()
	now := time.Now()
	if now.After(checkoutUSDToRUB.refreshAfter) {
		// Back off briefly on upstream failures so ordinary checkouts can keep loading.
		checkoutUSDToRUB.refreshAfter = now.Add(15 * time.Second)
		checkoutUSDToRUB.rate = nil
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cbrDailyRates, nil)
		if err != nil {
			return 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("exchange rate HTTP %d", resp.StatusCode)
		}
		rate, err := readUSDToRUB(resp.Body, now)
		if err != nil {
			return 0, err
		}
		checkoutUSDToRUB.rate = rate
		checkoutUSDToRUB.refreshAfter = now.Add(30 * time.Minute)
	}
	if checkoutUSDToRUB.rate == nil {
		return 0, errors.New("exchange rate unavailable")
	}
	return rubMinorUnits(cents, checkoutUSDToRUB.rate)
}

func rubMinorUnits(cents int64, rate *big.Rat) (int64, error) {
	converted := new(big.Rat).Mul(new(big.Rat).SetInt64(cents), rate)
	converted.Add(converted, big.NewRat(1, 2))
	rounded := new(big.Int).Quo(converted.Num(), converted.Denom())
	if !rounded.IsInt64() || rounded.Sign() <= 0 {
		return 0, errors.New("converted amount out of range")
	}
	return rounded.Int64(), nil
}

func checkoutRUBLabel(key string, p product, sandbox bool) string {
	return fmt.Sprintf("checkout-rub:%s:%t:%d:%d:%s", key, sandbox, p.ID, p.Amount, p.Currency)
}

func newCheckoutRUBQuote(key string, p product, sandbox bool, amount int64, now time.Time) (string, error) {
	raw := fmt.Sprintf("%d:%d", amount, now.Add(30*time.Minute).Unix())
	quote, err := sealSetting(raw, checkoutRUBLabel(key, p, sandbox))
	return hex.EncodeToString(quote), err
}

func checkoutRUBAmount(quote, key string, p product, sandbox bool, now time.Time) (int64, error) {
	if len(quote) > 160 {
		return 0, errors.New("invalid checkout quote")
	}
	encoded, err := hex.DecodeString(quote)
	if err != nil {
		return 0, err
	}
	raw, err := openSetting(encoded, checkoutRUBLabel(key, p, sandbox))
	if err != nil {
		return 0, err
	}
	amount, expiry, _ := strings.Cut(raw, ":")
	expiresAt, err := strconv.ParseInt(expiry, 10, 64)
	if err != nil || now.Unix() >= expiresAt {
		return 0, errors.New("checkout quote expired")
	}
	return strconv.ParseInt(amount, 10, 64)
}

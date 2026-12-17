package subconscious

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const priceProofFile = "billing-proofs.json"

// A proof records why an old scan failed, never a price. Bind it to the
// exact bill and job and retain it after the short-lived run directory expires.
type priceProof struct {
	Digest   string `json:"sha256"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}
type priceProofs map[string]priceProof

func proofKey(jobID, phase string, c pricedCall) string { return contentID([]any{jobID, phase, c}) }

func (book priceBook) withProofs(state string) priceBook {
	if state != "" {
		var proofs priceProofs
		if readJSONOptional(filepath.Join(state, priceProofFile), &proofs) == nil {
			book.proofs = proofs
		}
	}
	return book
}

func (proof priceProof) matches(log string) bool {
	if digest, err := hex.DecodeString(proof.Digest); err != nil || len(digest) != sha256.Size || proof.Size <= 0 || proof.Size > 16<<20 || proof.Modified <= 0 {
		return false
	}
	info, err := os.Lstat(log)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != proof.Size || info.ModTime().UnixNano() != proof.Modified {
		return false
	}
	file, err := os.Open(log)
	if err != nil {
		return false
	}
	defer file.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(file, proof.Size+1))
	return err == nil && n == proof.Size && hex.EncodeToString(h.Sum(nil)) == proof.Digest
}

func (book priceBook) verifiedCall(log string, c pricedCall) (pricedCall, bool) {
	if log == "" || len(book.proofs) == 0 || c.USD != nil || c.PricedAt.IsZero() {
		return c, false
	}
	dir := filepath.Dir(log)
	phase := "research"
	if filepath.Base(dir) == "binding" {
		phase = "binding"
		dir = filepath.Dir(dir)
	}
	proof, ok := book.proofs[proofKey(filepath.Base(dir), phase, c)]
	if !ok || !proof.matches(log) {
		return c, false
	}
	if phase == "research" && c.Identity == "rejected" && c.Model == "" && c.Usage != nil && proof.Size >= legacyLogLimit {
		c.Identity = "unreported"
		c = repriceCall(c, book, c.PricedAt)
		return c, c.USD != nil
	}
	if phase == "binding" && c.Usage == nil && c.Identity == "requested" && c.Model == c.Requested && proof.Digest == failureDigest() {
		rate := book.rate(c.Model, c.PricedAt)
		if rate == nil || rate.Basis != "api" || !rate.AcceptRequested {
			return c, false
		}
		c.Identity = "not_started"
		c.Rate = rate
		c.USD = new(float64)
		return c, true
	}
	return c, false
}

const invalidPluginTransport = "Error loading config.toml: invalid transport\nin `mcp_servers.cua_repl`\n\n"

func failureDigest() string {
	sum := sha256.Sum256([]byte(invalidPluginTransport))
	return hex.EncodeToString(sum[:])
}

func (a app) verifyOldBill(r ledgerRow, book priceBook) (string, priceProof, bool) {
	if r.Job == "" || r.Job != safeSession(r.Job) || len(r.Calls) != 1 {
		return "", priceProof{}, false
	}
	c := r.Calls[0]
	if c.USD != nil || c.PricedAt.IsZero() || c.Requested == "" {
		return "", priceProof{}, false
	}
	dir := filepath.Join(a.state, "runs", r.Job)
	phase := "research"
	switch {
	case r.Event == "finished" && c.Identity == "rejected" && c.Usage != nil && c.Model == "" && r.Model == c.Requested && string(r.RawExit) == "0":
	case r.Event == "utility_attempt_finished" && r.Phase == "binding" && r.Attempt != "" && c.Identity == "requested" && c.Usage == nil && c.Model == c.Requested:
		phase = "binding"
	default:
		return "", priceProof{}, false
	}
	var j job
	if readJSON(filepath.Join(dir, "job.json"), &j) != nil || j.ID != r.Job || j.Agent != r.Agent || phase == "research" && (j.Session == "" || j.Session != r.Session) {
		return "", priceProof{}, false
	}
	if phase == "binding" {
		dir = filepath.Join(dir, phase)
	}
	path := filepath.Join(dir, "codex.log")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 || info.ModTime().Before(c.PricedAt.Add(-time.Second)) || seconds(info.ModTime()) > r.At+1 {
		return "", priceProof{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return "", priceProof{}, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", priceProof{}, false
	}
	if phase == "research" {
		scan := billingScanner(bytes.NewReader(data))
		large, complete, started := false, false, false
		for scan.Scan() {
			var e struct {
				Type  string                     `json:"type"`
				Usage map[string]json.RawMessage `json:"usage"`
			}
			if complete || json.Unmarshal(scan.Bytes(), &e) != nil || e.Type == "" || (!started && e.Type != "thread.started") {
				return "", priceProof{}, false
			}
			started = true
			if len(scan.Bytes()) >= legacyLogLimit {
				large = true
			}
			if e.Type == "turn.completed" || e.Usage != nil {
				u := codexUsage(e.Usage)
				if e.Type != "turn.completed" || u == nil || *u != *c.Usage {
					return "", priceProof{}, false
				}
				complete = true
			}
		}
		if scan.Err() != nil || !complete || !large {
			return "", priceProof{}, false
		}
		if _, identity := codexIdentity(bytes.NewReader(data), c.Requested); identity != "unreported" {
			return "", priceProof{}, false
		}
	} else if !bytes.Equal(data, []byte(invalidPluginTransport)) {
		return "", priceProof{}, false
	}
	digest := sha256.Sum256(data)
	proof := priceProof{hex.EncodeToString(digest[:]), info.Size(), info.ModTime().UnixNano()}
	key := proofKey(r.Job, phase, c)
	book.proofs = priceProofs{key: proof}
	bill, ok := book.verifiedCall(path, c)
	return key, proof, ok && bill.Rate != nil && bill.Rate.Basis == "api"
}

func (a app) recoverPrices(apply bool, out io.Writer) error {
	book, err := readPrices()
	if err != nil {
		return err
	}
	rows, err := a.readLedgerStrict()
	if err != nil {
		return err
	}
	verified := priceProofs{}
	research, binding := 0, 0
	for _, r := range rows {
		if key, proof, ok := a.verifyOldBill(r, book); ok {
			verified[key] = proof
			if r.Event == "finished" {
				research++
			} else {
				binding++
			}
		}
	}
	// A changed retained log revokes its proof even after future cleanup.
	existing := book.withProofs(a.state).proofs
	revoke := priceProofs{}
	for _, r := range rows {
		if r.Job == "" || r.Job != safeSession(r.Job) || len(r.Calls) != 1 || r.Calls[0].USD != nil {
			continue
		}
		dir := filepath.Join(a.state, "runs", r.Job)
		phase := "research"
		if r.Phase == "binding" {
			phase = "binding"
			dir = filepath.Join(dir, phase)
		}
		key := proofKey(r.Job, phase, r.Calls[0])
		if p, ok := existing[key]; ok && !p.matches(filepath.Join(dir, "codex.log")) {
			revoke[key] = p
		}
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(a.state, priceProofFile)
	proofs := priceProofs{}
	if err := readJSONOptional(path, &proofs); err != nil {
		return err
	}
	if proofs == nil {
		return fmt.Errorf("invalid price proof file")
	}
	added := 0
	for key, v := range verified {
		if _, exists := proofs[key]; !exists {
			proofs[key] = v
			added++
		}
	}
	for key, prior := range revoke {
		if proofs[key] == prior {
			delete(proofs, key)
		}
	}
	if apply && (added > 0 || len(revoke) > 0) {
		if err := writeJSONAtomic(path, proofs); err != nil {
			return err
		}
	}
	return printJSON(out, map[string]any{"apply": apply, "research_rescanned": research, "binding_not_started": binding, "new_proofs": added, "revoked": len(revoke)}, "  ")
}

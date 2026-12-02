package subconscious

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
)

type policyPairOutcome struct {
	Outcome    string   `json:"outcome"`
	Verified   bool     `json:"verified"`
	Basis      string   `json:"basis"`
	Acceptance string   `json:"acceptance_ref"`
	Horizon    string   `json:"horizon"`
	Evidence   string   `json:"evidence_ref"`
	USD        *float64 `json:"usd"`
	AllSpend   bool     `json:"all_spend"`
}

type policyPairEvidence struct {
	Schema   int               `json:"schema"`
	Decision string            `json:"decision_id"`
	Run      policyPairOutcome `json:"run"`
	Skip     policyPairOutcome `json:"skip"`
}

type policyPairReceipt struct {
	Evidence policyPairEvidence `json:"evidence"`
	Source   policyObservation  `json:"source"`
}

func (e policyPairEvidence) validate() error {
	if e.Schema != 1 || !evidenceID.MatchString(e.Decision) {
		return fmt.Errorf("policy pair needs schema 1 and a decision ID")
	}
	for _, outcome := range []policyPairOutcome{e.Run, e.Skip} {
		if outcome.Outcome != "correct" || !outcome.Verified || !costBasis(outcome.Basis) ||
			outcome.USD == nil || !money(*outcome.USD) || !outcome.AllSpend {
			return fmt.Errorf("policy pair needs verified correct run and skip outcomes with explicit all-spend dollars")
		}
		for _, id := range []string{outcome.Acceptance, outcome.Horizon, outcome.Evidence} {
			if !evidenceID.MatchString(id) {
				return fmt.Errorf("policy pair needs acceptance, horizon and evidence reference IDs")
			}
		}
	}
	if e.Run.Basis != e.Skip.Basis || e.Run.Acceptance != e.Skip.Acceptance ||
		e.Run.Horizon != e.Skip.Horizon || e.Run.Evidence != e.Skip.Evidence {
		return fmt.Errorf("policy pair outcomes must share their basis, acceptance, horizon and evidence")
	}
	return nil
}

func (a app) recordPolicyPair(path string, out io.Writer) error {
	var evidence policyPairEvidence
	if err := readStrictFile(path, &evidence); err != nil {
		return err
	}
	if err := evidence.validate(); err != nil {
		return err
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	dir := filepath.Join(a.state, "policy-pairs")
	info, err := os.Lstat(dir)
	createDir := errors.Is(err, os.ErrNotExist)
	if !createDir {
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("policy pairs need a private directory")
		}
	}
	file := filepath.Join(dir, evidence.Decision+".json")
	var receipt policyPairReceipt
	info, err = os.Lstat(file)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("policy pair receipt must be a regular file")
		}
		if err := readStrictFile(file, &receipt); err != nil {
			return err
		}
		if !reflect.DeepEqual(receipt.Evidence, evidence) {
			return fmt.Errorf("policy pair decision %q already has different evidence", evidence.Decision)
		}
		if !receipt.Source.valid() || receipt.Source.ID != evidence.Decision || receipt.Source.Actual == actionUnavailable {
			return fmt.Errorf("policy pair decision %q has an invalid source receipt", evidence.Decision)
		}
		return printJSON(out, receipt, "  ")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	observations, err := a.readPolicyObservations()
	if err != nil {
		return err
	}
	var source *policyObservation
	for i := range observations {
		if observations[i].ID == evidence.Decision {
			if source != nil {
				return fmt.Errorf("policy pair decision %q has duplicate observations", evidence.Decision)
			}
			source = &observations[i]
		}
	}
	if source == nil {
		return fmt.Errorf("policy pair decision %q has no shadow observation", evidence.Decision)
	}
	if source.Actual != actionRun && source.Actual != actionSkip {
		return fmt.Errorf("policy pair decision %q was unavailable", evidence.Decision)
	}
	receipt = policyPairReceipt{Evidence: evidence, Source: *source}
	if createDir {
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
	}
	if err := writeJSONAtomic(file, receipt); err != nil {
		return err
	}
	return printJSON(out, receipt, "  ")
}

package threef

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"
	"golang.org/x/sys/unix"
)

type bridgeBookOwner struct {
	SourceChain string         `json:"sourceChain"`
	Account     common.Address `json:"account"`
	Signer      common.Address `json:"signer"`
}

type bridgeRoute struct {
	Chain          uint64         `json:"chain"`
	Manager        common.Address `json:"manager"`
	Asset          common.Address `json:"asset"`
	SourceToken    common.Address `json:"sourceToken"`
	TokenMessenger common.Address `json:"tokenMessenger"`
}

type bridgeBatch struct {
	Route       bridgeRoute        `json:"route"`
	SourceBlock uint64             `json:"sourceBlock"`
	Allocations []bridgeAllocation `json:"allocations"`
}

type bridgeAttemptID struct {
	Nonce    uint64      `json:"nonce"`
	Envelope common.Hash `json:"envelope"`
}

type bridgeAttempt struct {
	bridgeAttemptID

	Hashes  []common.Hash `json:"hashes"`
	Batches []bridgeBatch `json:"batches"`
}

type bridgeBookState struct {
	Version  int             `json:"version"`
	Owner    bridgeBookOwner `json:"owner"`
	Attempts []bridgeAttempt `json:"attempts"`
}

// The Run goroutine stages plans and reconciles chain evidence. The SDK's
// signing goroutine appends signed attempts. Published slices and amounts are
// immutable, so the RPC reads never hold the book's lock.
type bridgeBook struct {
	mu    sync.Mutex
	path  string
	lock  *os.File
	owner bridgeBookOwner
	state bridgeBookState
	plans map[common.Hash][]bridgeBatch
}

func openBridgeBook(path string, owner bridgeBookOwner) (*bridgeBook, error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, errors.Errorf("open bridge reservations lock: %w", err)
	}
	book := &bridgeBook{path: path, lock: lock, owner: owner, plans: make(map[common.Hash][]bridgeBatch)}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(errors.Errorf("lock bridge reservations: %w", err), book.Close())
	}
	if err := book.load(owner); err != nil {
		return nil, errors.Join(err, book.Close())
	}
	return book, nil
}

func (b *bridgeBook) load(owner bridgeBookOwner) error {
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return b.save(bridgeBookState{Version: 1, Owner: owner})
	}
	if err != nil {
		return errors.Errorf("read bridge reservations: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var state bridgeBookState
	if err := decoder.Decode(&state); err != nil {
		return errors.Errorf("decode bridge reservations: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("bridge reservations file contains trailing data")
	}
	if state.Version != 1 || state.Owner != owner {
		return errors.New("bridge reservations file version or owner differs from the configured source chain, account and signer")
	}
	for _, attempt := range state.Attempts {
		if len(attempt.Hashes) == 0 || len(attempt.Batches) == 0 {
			return errors.New("bridge reservations file has an incomplete signed attempt")
		}
		for _, batch := range attempt.Batches {
			for _, allocation := range batch.Allocations {
				if !allocation.valid() {
					return errors.New("bridge reservations file has an invalid allocation")
				}
			}
		}
	}
	b.state = state
	return nil
}

func (b *bridgeBook) Close() error { return b.lock.Close() }

func (b *bridgeBook) save(state bridgeBookState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return errors.Errorf("encode bridge reservations: %w", err)
	}
	if err := writeBridgeBook(b.path, raw); err != nil {
		return errors.Errorf("persist bridge reservations: %w", err)
	}
	b.state = state
	return nil
}

func writeBridgeBook(path string, raw []byte) (err error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	file, err := os.CreateTemp(filepath.Dir(path), ".bridge-reservations-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if _, err := file.Write(raw); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return dir.Sync()
}

func bridgeEnvelope(to common.Address, data []byte) common.Hash {
	return crypto.Keccak256Hash(to[:], data)
}

func (b *bridgeBook) stage(to common.Address, data []byte, batches []bridgeBatch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.plans[bridgeEnvelope(to, data)] = batches
}

func (b *bridgeBook) clearPlans() {
	b.mu.Lock()
	defer b.mu.Unlock()
	clear(b.plans)
}

// signed runs before the signer returns a transaction to the SDK. A failed
// write prevents the SDK from broadcasting either the original or a replacement.
func (b *bridgeBook) signed(tx *types.Transaction) error {
	if tx.To() == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	id := bridgeAttemptID{Nonce: tx.Nonce(), Envelope: bridgeEnvelope(*tx.To(), tx.Data())}
	hash := tx.Hash()
	for i, attempt := range b.state.Attempts {
		if attempt.bridgeAttemptID != id {
			continue
		}
		if slices.Contains(attempt.Hashes, hash) {
			return nil
		}
		state := b.state
		state.Attempts = slices.Clone(state.Attempts)
		attempt.Hashes = append(slices.Clone(attempt.Hashes), hash)
		state.Attempts[i] = attempt
		return b.save(state)
	}
	if batches := b.plans[id.Envelope]; len(batches) > 0 {
		state := b.state
		state.Attempts = append(slices.Clone(state.Attempts), bridgeAttempt{bridgeAttemptID: id, Hashes: []common.Hash{hash}, Batches: batches})
		return b.save(state)
	}
	return nil
}

func (b *bridgeBook) snapshot() []bridgeAttempt {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.Attempts
}

// Date and observed authorization block distinguish allocations to renewed requests.
type bridgeAllocationID struct {
	Request   common.Address
	Deadline  time.Time
	AuthBlock uint64
}

func (a bridgeAllocation) id() bridgeAllocationID {
	return bridgeAllocationID{Request: a.Request, Deadline: a.Deadline, AuthBlock: a.AuthBlock}
}

func (b *bridgeBook) prune(route bridgeRoute, release map[bridgeAllocationID]bool, failed map[bridgeAttemptID]bool) error {
	if len(release)+len(failed) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.state
	state.Attempts = make([]bridgeAttempt, 0, len(b.state.Attempts))
	for _, attempt := range b.state.Attempts {
		batches := make([]bridgeBatch, 0, len(attempt.Batches))
		for _, batch := range attempt.Batches {
			if batch.Route == route {
				if failed[attempt.bridgeAttemptID] {
					continue
				}
				batch.Allocations = slices.DeleteFunc(slices.Clone(batch.Allocations), func(a bridgeAllocation) bool { return release[a.id()] })
			}
			if len(batch.Allocations) > 0 {
				batches = append(batches, batch)
			}
		}
		if len(batches) > 0 {
			attempt.Batches = batches
			state.Attempts = append(state.Attempts, attempt)
		}
	}
	return b.save(state)
}

package sui

import (
	"context"
	"sync/atomic"

	"github.com/pkg/errors"

	rpcv2 "github.com/sentioxyz/sui-apis/sui/rpc/v2"

	"sentioxyz/sentio-core/chain/sui/types"
	"sentioxyz/sentio-core/common/envconf"
)

// Sui and IOTA gate every new on-chain data shape behind a protocol version: a new
// TransactionExpiration variant, a new FundsWithdrawal source or a new end-of-epoch kind only
// becomes possible once the chain reaches the protocol version that enables it. Our decoders are
// written against one snapshot of those shapes (the protos vendored in
// github.com/sentioxyz/sui-apis and the BCS types in chain/sui/types), so a protocol version
// nobody has reviewed may carry shapes this build cannot represent.
//
// On the json-rpc path that is safe by construction: TxSanityCheck requires the decoded
// transaction to re-encode byte-for-byte, so an unknown shape fails loudly and halts slot loading.
// The grpc path has no such backstop - proto3 drops unknown enum values and unknown fields without
// an error, so an unreviewed protocol version is persisted with fields silently missing. This
// guard gives the grpc path the same halt-instead-of-guess behavior.
//
// Raising these numbers is a deliberate review step, not a version bump: sync
// github.com/sentioxyz/sui-apis with upstream, regenerate the bindings, diff the new shapes
// against chain/sui/types (the sui-types staged snapshot is the authoritative BCS layout), and
// only then raise the constant here. To unblock a chain before that work lands - having checked
// that the new version changes nothing we read - raise the matching environment variable instead.
const (
	// maxSupportedSuiProtocolVersion is the highest Sui protocol version whose data shapes have
	// been reviewed against this build. 137 added TransactionExpiration::Validity (with
	// allowed_proposers) and the FundsWithdrawal SENDER_ALLOWANCE source. 138 adds no shape: it
	// bumps the gas model to 15 and turns on check_object_funds_withdraw_in_execution off
	// mainnet, and the BumpOnly exit it introduces is an execution fallback whose effects are
	// ordinary version bumps of the inputs. 139 adds the ML-DSA-65 signature scheme (a new
	// CompressedSignature/PublicKey variant inside multisig, and SignatureScheme MLDSA65 in grpc)
	// and turns on forwarding addresses, whose ForwardingAddressRegistryCreate end-of-epoch kind
	// is already modeled. 140 adds no shape: native vector bulk operations and a consensus block
	// shuffle on devnet. 141 adds no shape either: a refined effects size estimate and a limit on
	// accumulator events per transaction. 142 adds none: a Groth16 verifying-key length check, the
	// sui::clock::borrow and object::is_shared_input_impl natives, a secp256r1 ecrecover x-range
	// check, explicit Move binary format limits and defer_owned_object_double_spend everywhere.
	// 143 adds none: it only moves execution to version 5 and sets the package arena size.
	// 144 adds none: timestamp-based expiration (off mainnet and testnet) only starts enforcing the
	// min_timestamp/max_timestamp fields ValidDuring and Validity already carry, and the rest is
	// the staggered-submission signal, a consensus parameter. 145 adds none: it rejects ML-DSA-65
	// members in the legacy multisig format and turns ML-DSA-65 account signatures on for
	// mainnet, a scheme modeled since 139. 146 turns on coin regulation: the FundsWithdrawal
	// FROZEN_ADDRESS source (WithdrawFrom::FrozenAddress with seized_from and seize_auth) and the
	// FreezeListCreate end-of-epoch kind, both modeled here ahead of their activation. The rest of
	// 146 adds no shape: it rejects secp256r1 keys in the SEC1 compact encoding, requires
	// compressed BLS12-381 protocol keys in validator metadata, charges a flat amount for mutable
	// inputs of configured system objects and bounds how long a consensus handler checkpoint queue
	// may stay undrained. 147 adds none: it charges for type instantiations and applies the
	// pre-execution charge to transactions that fail early. 148 turns secp384r1 account signatures
	// on for devnet: SignatureScheme SECP384R1 in grpc and a new CompressedSignature/PublicKey
	// variant inside multisig. The rest of 148 adds no shape: validators may register post-quantum
	// public keys in their metadata (devnet only), validators share denied signature schemes
	// through consensus, a multisig whose signature count differs from its bitmap is rejected,
	// the ML-DSA-65 verification Move native is priced and turned on off mainnet, gasless
	// transactions get separate data and signature size limits, and the transaction digest is
	// read through a native while the TxContext digest field stays empty. 149 turns versioned
	// zkLogin V2 authenticators on for devnet: SignatureScheme VERSIONED_ZKLOGIN and the
	// versioned_zklogin fields of UserSignature and the multisig members in grpc, and a
	// CompressedSignature/PublicKey ZkLoginV2 variant (with VersionedZkLoginPublicIdentifier)
	// inside multisig. The rest of 149 adds no shape: devnet signs consensus blocks with
	// Ed25519 + FN-DSA-512 worker keys and resets the deprecated zklogin_circuit_mode. The
	// transaction data changes with none of 147, 148 and 149.
	maxSupportedSuiProtocolVersion = 149
	// maxSupportedIotaProtocolVersion is the same for IOTA, whose protocol versions are numbered
	// independently of Sui's. 36 adds no shape either: it only tightens validation (input object
	// versions are checked from the transaction bytes, `<SELF>` is rejected as an identifier) and
	// makes the Move enum variant limit explicit in the config. 37 and 38 only tighten validation
	// too (published module headers, MoveAuthenticator inputs, PTB indices at signing time); the
	// two ExecutionError variants 38 adds live in effects, not in the transaction data. 39 changes
	// only validation, consensus and staking parameters (mixed-scheme multisig, Groth16 verifying
	// key checks, deprecated global storage ops, validator stake thresholds, DKG timeout). 40 adds
	// no shape we read: it meters the instantiation-loop check, limits Move-call argument values,
	// rejects `<SELF>` identifiers and bumps the gas model to 3. Its validator attestation (devnet
	// only) lands in the checkpoint summary's opaque version_specific_data, not in transactions.
	// 41 adds no shape on mainnet or testnet: a consensus commit rule off mainnet and a secp256r1
	// ecrecover x-range check. Its enable_transaction_dependencies flag is on for neither network;
	// the CallArg::TransactionDependency input it gates is BCS variant 2, the index Sui gives
	// FundsWithdrawal. 42 turns the P-COOL flow on for testnet, which
	// brings the TransactionDenyRulesCreate end-of-epoch kind (BCS variant 4, a unit, in the
	// end-of-epoch transaction that activates the version) and the TransactionDenyRulesUpdate
	// transaction kind (variant 6). Its ClaimAccount transaction kind (variant 7) and 41's
	// TransactionDependency input stay devnet-only; all four are modeled here now. The rest of 42
	// adds no shape: Move natives and their gas costs, authenticator signature costs, scorer and
	// attestation parameters, loaded child value and binary table limits, and the validator
	// attestation that lands in the checkpoint summary's opaque version_specific_data.
	// 43 turns ClaimAccount on for testnet, together with the built-in Move authenticators and
	// SmartAccounts, whose signatures travel as opaque bytes; it adds no shape beyond the
	// already modeled ClaimAccount kind. 44 changes nothing.
	maxSupportedIotaProtocolVersion = 44
)

// Overrides for the constants above; 0 disables the guard for that variation entirely.
var (
	configuredMaxSuiProtocolVersion = envconf.LoadUInt64(
		"SENTIO_SUI_MAX_PROTOCOL_VERSION", maxSupportedSuiProtocolVersion)
	configuredMaxIotaProtocolVersion = envconf.LoadUInt64(
		"SENTIO_IOTA_MAX_PROTOCOL_VERSION", maxSupportedIotaProtocolVersion)
)

func maxSupportedProtocolVersion(variation types.Variation) uint64 {
	if variation == types.VariationIOTA {
		return configuredMaxIotaProtocolVersion
	}
	return configuredMaxSuiProtocolVersion
}

// protocolGuard halts slot loading when the chain runs a protocol version this build has not been
// reviewed against. It checks two things per checkpoint, both cheap:
//
//   - the epoch the checkpoint belongs to, resolved once per epoch through the node (one call per
//     epoch, i.e. roughly one per day);
//   - the next epoch's version announced in an end-of-epoch checkpoint, which costs nothing and
//     catches an upgrade one checkpoint *before* the new shapes can appear.
//
// Resolving an epoch is safe even for an old checkpoint: nodes prune epochs and checkpoints
// together, and the epoch window is the wider of the two, so a checkpoint that resolves always has
// a resolvable epoch (verified on our nodes: mainnet answers for epoch 13 of checkpoint 1000000,
// while testnet, which is pruned, refuses that checkpoint outright and never reaches this check).
// A node that cannot answer marks the client broken for the task, so the pool retries on another.
type protocolGuard struct {
	variation types.Variation
	// max is 0 when the guard is disabled.
	max uint64

	// checkedUpTo is one past the highest epoch whose protocol version was accepted. Every epoch
	// below it is covered without asking again: the protocol version never moves down, so an
	// accepted epoch vouches for all earlier ones (backfilling an old range included). 0 means
	// nothing has been checked yet, which is why the bound is exclusive — epoch 0 must not pass
	// for free. A rejected epoch never advances it: every checkpoint in it must keep failing.
	checkedUpTo atomic.Uint64
}

func newProtocolGuard(variation types.Variation) *protocolGuard {
	return &protocolGuard{
		variation: variation,
		max:       maxSupportedProtocolVersion(variation),
	}
}

func (g *protocolGuard) enabled() bool {
	return g != nil && g.max > 0
}

func (g *protocolGuard) overrideEnvName() string {
	if g.variation == types.VariationIOTA {
		return "SENTIO_IOTA_MAX_PROTOCOL_VERSION"
	}
	return "SENTIO_SUI_MAX_PROTOCOL_VERSION"
}

func (g *protocolGuard) accept(version uint64, epoch uint64, sn uint64, announced bool) error {
	if version <= g.max {
		return nil
	}
	what := "runs"
	if announced {
		what = "is about to switch to"
	}
	return errors.Errorf(
		"%s checkpoint %d (epoch %d) %s protocol version %d, above the highest reviewed version %d: "+
			"this build may not know every data shape that version allows, and the grpc path would drop "+
			"the ones it does not know without an error. Sync github.com/sentioxyz/sui-apis with upstream, "+
			"regenerate, review chain/sui/types against the new layout, then raise the limit (override: %s)",
		g.variation, sn, epoch, what, version, g.max, g.overrideEnvName())
}

// fetchEpochVersion resolves the protocol version of one epoch.
type fetchEpochVersion func(ctx context.Context, epoch uint64) (uint64, error)

// check validates the checkpoint's own epoch and, when the checkpoint ends an epoch, the version
// announced for the next one. fetch is called at most once per epoch.
func (g *protocolGuard) check(ctx context.Context, ck *rpcv2.Checkpoint, fetch fetchEpochVersion) error {
	if !g.enabled() {
		return nil
	}
	summary := ck.GetSummary()
	sn, epoch := summary.GetSequenceNumber(), summary.GetEpoch()

	// The end-of-epoch announcement is already in the checkpoint: catch the upgrade before the
	// first checkpoint that may carry the new shapes.
	if next := summary.GetEndOfEpochData().GetNextEpochProtocolVersion(); next > 0 {
		if err := g.accept(next, epoch+1, sn, true); err != nil {
			return err
		}
		// The protocol version only ever moves up: a validator votes for next+1 and stops at
		// the highest version a quorum supports (sui-core choose_protocol_version_and_system_
		// packages_v2), so an accepted next epoch vouches for this one too. The announcement is
		// consensus data rather than a node's reply, so trust it for both epochs and skip the
		// lookup — while slots are loaded in order, this hands the check from one epoch to the
		// next and GetEpoch is never called again.
		g.markChecked(epoch + 1)
		return nil
	}

	if g.isChecked(epoch) {
		return nil
	}

	version, err := fetch(ctx, epoch)
	if err != nil {
		return errors.Wrapf(err, "resolve protocol version of epoch %d", epoch)
	}
	if version == 0 {
		// Defensive: the fetcher already rejects a reply without a version, and accepting the
		// epoch here would be fail-open - a process starting inside an epoch that upgraded while
		// it was down would then persist unknown shapes until the next end-of-epoch
		// announcement, which is the one case this lookup exists for.
		return errors.Errorf("%s epoch %d has no protocol version at checkpoint %d; refusing to "+
			"load it unchecked", g.variation, epoch, sn)
	}
	if err = g.accept(version, epoch, sn, false); err != nil {
		return err
	}

	g.markChecked(epoch)
	return nil
}

func (g *protocolGuard) isChecked(epoch uint64) bool {
	return epoch < g.checkedUpTo.Load()
}

func (g *protocolGuard) markChecked(epoch uint64) {
	for {
		cur := g.checkedUpTo.Load()
		if epoch+1 <= cur {
			return
		}
		if g.checkedUpTo.CompareAndSwap(cur, epoch+1) {
			return
		}
	}
}

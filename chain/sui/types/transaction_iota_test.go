package types

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"sentioxyz/sentio-core/chain/sui/types/serde"
)

// The shapes below are IOTA-only. Unless a test says otherwise its bytes are derived by hand from
// the iota-core staged snapshot (crates/iota-core/tests/staged/iota.yaml), not captured from a
// transaction and never produced by this package's own encoder.

func decodeHexForSelector(t *testing.T, hexStr string, variation Variation, out any) error {
	t.Helper()
	raw, err := hex.DecodeString(hexStr)
	require.NoError(t, err)
	return serde.NewDecoderForSelector(bytes.NewReader(raw), string(variation)).Decode(out)
}

func encodeHexForSelector(t *testing.T, variation Variation, in any) string {
	t.Helper()
	buf := bytes.NewBuffer(nil)
	require.NoError(t, serde.NewEncoderForSelector(buf, string(variation)).Encode(in))
	return hex.EncodeToString(buf.Bytes())
}

// TransactionDenyRulesCreate is IOTA's EndOfEpochTransactionKind variant 4, a unit. A real one is
// in testdata/iota/end-of-epoch-deny-rules-create.json.
func Test_Iota_EndOfEpoch_TransactionDenyRulesCreate_RoundTrip(t *testing.T) {
	var eoe EndOfEpochTransactionSingle
	require.NoError(t, decodeHexForSelector(t, "04", VariationIOTA, &eoe))
	require.NotNil(t, eoe.TransactionDenyRulesCreate)
	assert.Nil(t, eoe.CoinDenyListStateCreate)
	assert.Equal(t, "04", encodeHexForSelector(t, VariationIOTA, &eoe))

	// the json-rpc reply spells the unit variant as a bare string
	b, err := json.Marshal(eoe)
	require.NoError(t, err)
	assert.Equal(t, `"TransactionDenyRulesCreate"`, string(b))
	var back EndOfEpochTransactionSingle
	require.NoError(t, json.Unmarshal(b, &back))
	assert.NotNil(t, back.TransactionDenyRulesCreate)

	// sui gives variant 4 to CoinDenyListStateCreate, and iota has no variant 5
	var onSui EndOfEpochTransactionSingle
	require.NoError(t, decodeHexForSelector(t, "04", VariationSUI, &onSui))
	assert.Nil(t, onSui.TransactionDenyRulesCreate)
	assert.NotNil(t, onSui.CoinDenyListStateCreate)
	var unknown EndOfEpochTransactionSingle
	assert.Error(t, decodeHexForSelector(t, "05", VariationIOTA, &unknown))
}

const (
	denyRulesAddr1 = "1111111111111111111111111111111111111111111111111111111111111111"
	denyRulesAddr2 = "2222222222222222222222222222222222222222222222222222222222222222"
	denyRulesAddr3 = "3333333333333333333333333333333333333333333333333333333333333333"
	denyRulesAddr4 = "4444444444444444444444444444444444444444444444444444444444444444"
)

// TransactionKind variant 6 on IOTA.
const denyRulesUpdateHex = "06" + // TransactionKind variant 6: TransactionDenyRulesUpdate
	"f102000000000000" + // epoch = 753, u64 little-endian
	"0a00000000000000" + // round = 10
	"02" + denyRulesAddr1 + denyRulesAddr2 + // added_addresses: 2 x 32 raw bytes
	"00" + // removed_addresses: empty
	"01" + denyRulesAddr3 + // added_objects
	"00" + // removed_objects
	"00" + // added_packages
	"01" + denyRulesAddr4 + // removed_packages
	"01" + "00" + "01" + "00" + "00" + "01" + // the six *_disabled switches, in declaration order
	"0700000000000000" // deny_rules_obj_initial_shared_version = 7

func Test_Iota_TransactionDenyRulesUpdate_RoundTrip(t *testing.T) {
	var kind TransactionKind
	require.NoError(t, decodeHexForSelector(t, denyRulesUpdateHex, VariationIOTA, &kind))
	u := kind.TransactionDenyRulesUpdate
	require.NotNil(t, u)
	assert.Equal(t, "TransactionDenyRulesUpdate", kind.Kind())
	assert.Equal(t, "753", u.Epoch.String())
	assert.Equal(t, "10", u.Round.String())
	assert.Equal(t, []Address{StrToAddressMust("0x" + denyRulesAddr1), StrToAddressMust("0x" + denyRulesAddr2)},
		u.AddedAddresses)
	assert.Empty(t, u.RemovedAddresses)
	assert.Equal(t, []ObjectID{StrToObjectIDMust("0x" + denyRulesAddr3)}, u.AddedObjects)
	assert.Empty(t, u.RemovedObjects)
	assert.Empty(t, u.AddedPackages)
	assert.Equal(t, []ObjectID{StrToObjectIDMust("0x" + denyRulesAddr4)}, u.RemovedPackages)
	assert.True(t, u.PackagePublishDisabled)
	assert.False(t, u.PackageUpgradeDisabled)
	assert.True(t, u.SharedObjectDisabled)
	assert.False(t, u.UserTransactionDisabled)
	assert.False(t, u.ReceivingObjectsDisabled)
	assert.True(t, u.MoveAuthenticatorDisabled)
	assert.Equal(t, uint64(7), u.DenyRulesObjInitialSharedVersion)
	assert.Equal(t, denyRulesUpdateHex, encodeHexForSelector(t, VariationIOTA, &kind))

	// sui's variant 6 is RandomnessStateUpdate, and iota has no variant 8
	var onSui TransactionKind
	if err := decodeHexForSelector(t, denyRulesUpdateHex, VariationSUI, &onSui); err == nil {
		assert.Nil(t, onSui.TransactionDenyRulesUpdate)
	}
	var unknown TransactionKind
	assert.Error(t, decodeHexForSelector(t, "08", VariationIOTA, &unknown))
}

// The json shape follows IotaTransactionDenyRulesUpdate (iota-json-rpc-types): snake_case, u64 as
// strings, and no deny_rules_obj_initial_shared_version, which only the BCS carries.
func Test_Iota_TransactionDenyRulesUpdate_JSON(t *testing.T) {
	reply := `{"kind":"TransactionDenyRulesUpdate","epoch":"753","round":"10",` +
		`"added_addresses":["0x` + denyRulesAddr1 + `","0x` + denyRulesAddr2 + `"],"removed_addresses":[],` +
		`"added_objects":["0x` + denyRulesAddr3 + `"],"removed_objects":[],` +
		`"added_packages":[],"removed_packages":["0x` + denyRulesAddr4 + `"],` +
		`"package_publish_disabled":true,"package_upgrade_disabled":false,"shared_object_disabled":true,` +
		`"user_transaction_disabled":false,"receiving_objects_disabled":false,"move_authenticator_disabled":true}`

	var kind TransactionKind
	require.NoError(t, json.Unmarshal([]byte(reply), &kind))
	require.NotNil(t, kind.TransactionDenyRulesUpdate)
	b, err := json.Marshal(kind)
	require.NoError(t, err)
	assert.JSONEq(t, reply, string(b))
	assert.NotContains(t, string(b), "initial_shared_version")

	// the json reply plus the version the BCS alone carries re-encodes to the exact bytes
	kind.TransactionDenyRulesUpdate.DenyRulesObjInitialSharedVersion = 7
	assert.Equal(t, denyRulesUpdateHex, encodeHexForSelector(t, VariationIOTA, &kind))
}

const claimAccountPubKey = "abababababababababababababababababababababababababababababababab"

// TransactionKind variant 7 on IOTA.
const claimAccountHex = "07" + // TransactionKind variant 7: ClaimAccount
	"00" + // ClaimAccountTransaction.kind: AccountClaimKind variant 0 SmartAccount
	"00" + // public_key_scheme: u8, 0 = Ed25519
	"20" + claimAccountPubKey // public_key_raw_bytes: ULEB128 length 32, then the bytes

func Test_Iota_ClaimAccount_RoundTrip(t *testing.T) {
	var kind TransactionKind
	require.NoError(t, decodeHexForSelector(t, claimAccountHex, VariationIOTA, &kind))
	require.NotNil(t, kind.ClaimAccount)
	assert.Equal(t, "ClaimAccount", kind.Kind())
	claim := kind.ClaimAccount.AccountKind.SmartAccount
	require.NotNil(t, claim)
	assert.Equal(t, uint8(0), claim.PublicKeyScheme)
	assert.Equal(t, claimAccountPubKey, hex.EncodeToString(claim.PublicKeyRawBytes))
	assert.Equal(t, claimAccountHex, encodeHexForSelector(t, VariationIOTA, &kind))

	// IotaAccountClaimKind is internally tagged with a camelCase variant name
	pubKeyBase64 := "q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s="
	reply := `{"kind":"ClaimAccount","account_kind":{"type":"smartAccount","public_key_scheme":0,` +
		`"public_key_raw_bytes":"` + pubKeyBase64 + `"}}`
	b, err := json.Marshal(kind)
	require.NoError(t, err)
	assert.JSONEq(t, reply, string(b))
	var back TransactionKind
	require.NoError(t, json.Unmarshal([]byte(reply), &back))
	assert.Equal(t, claimAccountHex, encodeHexForSelector(t, VariationIOTA, &back))

	// an account kind past SmartAccount must fail, in BCS and in json
	var unknown TransactionKind
	assert.Error(t, decodeHexForSelector(t, "0701", VariationIOTA, &unknown))
	assert.Error(t, json.Unmarshal([]byte(strings.Replace(reply, "smartAccount", "other", 1)), &unknown))
	// sui has no variant 7 payload of this shape (its variant 7 is ConsensusCommitPrologueV2)
	var onSui TransactionKind
	if err := decodeHexForSelector(t, claimAccountHex, VariationSUI, &onSui); err == nil {
		assert.Nil(t, onSui.ClaimAccount)
	}
}

const dependencyDigestHex = "5555555555555555555555555555555555555555555555555555555555555555"

// CallArg variant 2 on IOTA: TransactionDependency(TransactionDigest). Sui gives the same index to
// FundsWithdrawal.
const transactionDependencyHex = "02" + // CallArg variant 2
	"20" + dependencyDigestHex // Digest is BYTES: ULEB128 length 32, then the bytes

func Test_Iota_CallArg_TransactionDependency_RoundTrip(t *testing.T) {
	var arg CallArg
	require.NoError(t, decodeHexForSelector(t, transactionDependencyHex, VariationIOTA, &arg))
	require.NotNil(t, arg.TransactionDependency)
	assert.Nil(t, arg.FundsWithdrawal)
	assert.Equal(t, dependencyDigestHex, hex.EncodeToString(arg.TransactionDependency[:]))
	assert.Equal(t, transactionDependencyHex, encodeHexForSelector(t, VariationIOTA, &arg))

	// IotaCallArg::TransactionDependency: {"type":"transactionDependency","digest":<base58>}
	b, err := json.Marshal(arg)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"transactionDependency","digest":"`+arg.TransactionDependency.String()+`"}`, string(b))
	var back CallArg
	require.NoError(t, json.Unmarshal(b, &back))
	require.NotNil(t, back.TransactionDependency)
	assert.Equal(t, transactionDependencyHex, encodeHexForSelector(t, VariationIOTA, &back))
	assert.NotNil(t, arg.MarshalStructpb().GetStructValue())

	// the two chains' variant 2 must not cross over
	var onSui CallArg
	if err := decodeHexForSelector(t, transactionDependencyHex, VariationSUI, &onSui); err == nil {
		assert.Nil(t, onSui.TransactionDependency)
	}
	buf := bytes.NewBuffer(nil)
	assert.Error(t, serde.NewEncoderForSelector(buf, string(VariationSUI)).Encode(&arg))
	var fundsOnIota CallArg
	require.NoError(t, decodeHexForSelector(t, frozenAddressWithdrawalHex, VariationSUI, &fundsOnIota))
	assert.Error(t, serde.NewEncoderForSelector(buf, string(VariationIOTA)).Encode(&fundsOnIota))
	// iota has no CallArg variant 3
	var unknown CallArg
	assert.Error(t, decodeHexForSelector(t, "03", VariationIOTA, &unknown))
}

// The structpb form (what processors receive) must carry the same shape as the json form: it is
// built by reflection, not through MarshalJSON, so each custom json shape needs its own
// MarshalStructpb.
func Test_Iota_NewShapes_StructpbMatchesJSON(t *testing.T) {
	var denyRulesUpdate, claimAccount TransactionKind
	require.NoError(t, decodeHexForSelector(t, denyRulesUpdateHex, VariationIOTA, &denyRulesUpdate))
	require.NoError(t, decodeHexForSelector(t, claimAccountHex, VariationIOTA, &claimAccount))
	var dependency CallArg
	require.NoError(t, decodeHexForSelector(t, transactionDependencyHex, VariationIOTA, &dependency))
	var denyRulesCreate EndOfEpochTransactionSingle
	require.NoError(t, decodeHexForSelector(t, "04", VariationIOTA, &denyRulesCreate))

	cases := map[string]interface {
		MarshalStructpb() *structpb.Value
	}{
		"TransactionDenyRulesUpdate": denyRulesUpdate,
		"ClaimAccount":               claimAccount,
		"TransactionDependency":      dependency,
		"TransactionDenyRulesCreate": denyRulesCreate,
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			want, err := json.Marshal(v)
			require.NoError(t, err)
			got, err := v.MarshalStructpb().MarshalJSON()
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}

	// and the structpb form of a ClaimAccount decodes back through the json path
	pb, err := claimAccount.MarshalStructpb().MarshalJSON()
	require.NoError(t, err)
	var back TransactionKind
	require.NoError(t, json.Unmarshal(pb, &back))
	assert.Equal(t, claimAccountHex, encodeHexForSelector(t, VariationIOTA, &back))
}

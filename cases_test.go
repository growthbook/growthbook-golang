package growthbook

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/growthbook/growthbook-golang/internal/condition"
	"github.com/growthbook/growthbook-golang/internal/value"
	"github.com/stretchr/testify/require"
)

type cases struct {
	EvalCondition              JsonTuples[evalConditionCase]          `json:"evalCondition"`
	ChooseVariation            JsonTuples[chooseVariationCase]        `json:"chooseVariation"`
	Hash                       JsonTuples[hashCase]                   `json:"hash"`
	Run                        JsonTuples[runCase]                    `json:"run"`
	Feature                    JsonTuples[featureCase]                `json:"feature"`
	GetBucketRange             JsonTuples[getBucketRangeCase]         `json:"getBucketRange"`
	GetQueryStringOverride     JsonTuples[getQueryStringOverrideCase] `json:"getQueryStringOverride"`
	InNamespace                JsonTuples[inNamespaceCase]            `json:"inNamespace"`
	GetEqualWeights            JsonTuples[getEqualWeightsCase]        `json:"getEqualWeights"`
	Decrypt                    JsonTuples[decryptCase]                `json:"decrypt"`
	StickyBucket               JsonTuples[stickyBucketTestCase]       `json:"stickyBucket"`
	ContextualBandit           JsonTuples[featureCase]                `json:"contextualBandit"`
	SavedGroupReferencesV2     savedGroupReferencesV2Cases            `json:"savedGroupReferencesV2"`
	SavedGroupReferencesRemote savedGroupReferencesRemoteCases        `json:"savedGroupReferencesRemote"`
	PruneCondition             JsonTuples[pruneConditionCase]         `json:"pruneCondition"`
	ReducePayload              JsonTuples[reducePayloadCase]          `json:"reducePayload"`
	TeamDraft                  JsonTuples[teamDraftCase]              `json:"teamDraft"`
	Interleave                 JsonTuples[interleaveCase]             `json:"interleave"`
}

type savedGroupReferencesRemoteCases struct {
	EvalCondition JsonTuples[evalConditionCase] `json:"evalCondition"`
	Feature       JsonTuples[featureCase]       `json:"feature"`
}

type savedGroupReferencesV2Cases struct {
	EvalCondition JsonTuples[evalConditionCase] `json:"evalCondition"`
	Feature       JsonTuples[featureCase]       `json:"feature"`
	Run           JsonTuples[runCase]           `json:"run"`
}

type evalConditionCase struct {
	Name   string
	Cond   condition.Base
	Attrs  map[string]any
	Res    bool
	Groups condition.SavedGroups
}

type pruneConditionCase struct {
	Name        string
	Cond        map[string]any
	Attrs       Attributes
	Expected    any
	SavedGroups map[string]any
}

type reducePayloadCase struct {
	Name  string
	Input struct {
		Payload          json.RawMessage `json:"payload"`
		GlobalAttributes Attributes      `json:"globalAttributes"`
		Attributes       Attributes      `json:"attributes"`
		Include          *payloadFilters `json:"include"`
		Exclude          *payloadFilters `json:"exclude"`
		Prerequisites    string          `json:"prerequisites"`
	}
	Expected json.RawMessage
}

type payloadFilters struct {
	Projects     []string         `json:"projects"`
	Tags         []string         `json:"tags"`
	CustomFields map[string][]any `json:"customFields"`
}

func (f *payloadFilters) filters() PayloadFilters {
	if f == nil {
		return PayloadFilters{}
	}
	return PayloadFilters{Projects: f.Projects, Tags: f.Tags, CustomFields: f.CustomFields}
}

type chooseVariationCase struct {
	Name     string
	N        float64
	Ranges   []BucketRange
	Expected int
}

type hashCase struct {
	Seed     string
	Value    string
	Version  int
	Expected *float64
}

type runCase struct {
	Name         string
	Env          env
	Exp          *Experiment
	Value        FeatureValue
	InExperiment bool
	HashUsed     bool
}

type featureCase struct {
	Name        string
	Env         env
	FeatureName string
	Expected    *expectedFeatureResult
}

// expectedFeatureResult decodes a corpus expected FeatureResult, stringifying
// only the nested experimentResult's own hashValue field (see
// stringifyTopLevelHashValue). Feature values that happen to contain a
// hashValue key are left untouched.
type expectedFeatureResult struct{ FeatureResult }

func (e *expectedFeatureResult) UnmarshalJSON(data []byte) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	if raw, ok := obj["experimentResult"]; ok {
		fixed, err := stringifyTopLevelHashValue(raw)
		if err != nil {
			return err
		}
		obj["experimentResult"] = fixed
		if data, err = json.Marshal(obj); err != nil {
			return err
		}
	}
	return json.Unmarshal(data, &e.FeatureResult)
}

// expectedExperimentResult is the ExperimentResult counterpart of
// expectedFeatureResult.
type expectedExperimentResult struct{ ExperimentResult }

func (e *expectedExperimentResult) UnmarshalJSON(data []byte) error {
	data, err := stringifyTopLevelHashValue(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, &e.ExperimentResult)
}

type getBucketRangeCase struct {
	Name   string
	Inputs JsonTuple[struct {
		Num      int
		Coverage float64
		Weights  []float64
	}]
	Expected []BucketRange
}

type getQueryStringOverrideCase struct {
	Name          string
	Key           string
	Url           string
	NumVariations int
	Expected      *int
}

type inNamespaceCase struct {
	Name      string
	Id        string
	Namespace *Namespace
	Expected  bool
}

type getEqualWeightsCase struct {
	NumVariations int
	Expected      []float64
}

type decryptCase struct {
	Name      string
	Encrypted string
	Key       string
	Expected  string
}

type stickyBucketTestCase struct {
	Name                string
	Env                 env
	ExistingAssignments []StickyBucketAssignmentDoc
	FeatureName         string
	Expected            *expectedExperimentResult
	ExpectedAssignments map[string]*StickyBucketAssignmentDoc
}

type env struct {
	Attributes        Attributes                  `json:"attributes"`
	Features          FeatureMap                  `json:"features"`
	Enabled           *bool                       `json:"enabled"`
	Url               string                      `json:"url"`
	ForcedVariations  ForcedVariationsMap         `json:"forcedVariations"`
	QaMode            *bool                       `json:"qaMode"`
	SavedGroups       condition.SavedGroups       `json:"savedGroups"`
	ContextualBandits ContextualBanditDefinitions `json:"contextualBandits"`
	RemoteGroupIds    []string                    `json:"remoteGroupIds"`
}

type JsonTuple[T any] struct {
	val T
}

func (t *JsonTuple[T]) UnmarshalJSON(data []byte) error {
	var fields []json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}

	val := reflect.ValueOf(&t.val).Elem()
	valType := val.Type()
	for i, elemText := range fields {
		err := json.Unmarshal(elemText, val.Field(i).Addr().Interface())
		if err != nil {
			return fmt.Errorf("Failed to unmarshal %v field from %s case: %w", valType.Field(i).Name, fields[0], err)
		}
	}
	return nil
}

type JsonTuples[T JsonCase] []JsonTuple[T]
type JsonCase interface{ test(t *testing.T) }

func (ts JsonTuples[T]) run(name string, t *testing.T) {
	t.Run(name, func(t *testing.T) {
		for _, tuple := range ts {
			tuple.val.test(t)
		}
	})
}

func TestCasesJson(t *testing.T) {
	file := "cases.json"
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cases cases
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}

	cases.EvalCondition.run("evalCondition", t)
	cases.ChooseVariation.run("chooseVariation", t)
	cases.Hash.run("hash", t)
	cases.Run.run("run", t)
	cases.Feature.run("feature", t)
	cases.GetBucketRange.run("getBucketRange", t)
	cases.GetQueryStringOverride.run("getQueryStringOverride", t)
	cases.InNamespace.run("inNamespace", t)
	cases.GetEqualWeights.run("getEqualWeights", t)
	cases.Decrypt.run("decrypt", t)
	cases.StickyBucket.run("stickyBucket", t)
	cases.ContextualBandit.run("contextualBandit", t)
	cases.PruneCondition.run("pruneCondition", t)
	cases.ReducePayload.run("reducePayload", t)
	cases.TeamDraft.run("teamDraft", t)
	cases.Interleave.run("interleave", t)
	t.Run("savedGroupReferencesV2", func(t *testing.T) {
		require.NotEmpty(t, cases.SavedGroupReferencesV2.EvalCondition)
		require.NotEmpty(t, cases.SavedGroupReferencesV2.Feature)
		require.NotEmpty(t, cases.SavedGroupReferencesV2.Run)
		cases.SavedGroupReferencesV2.EvalCondition.run("evalCondition", t)
		cases.SavedGroupReferencesV2.Feature.run("feature", t)
		cases.SavedGroupReferencesV2.Run.run("run", t)
	})
	t.Run("savedGroupReferencesRemote", func(t *testing.T) {
		require.NotEmpty(t, cases.SavedGroupReferencesRemote.EvalCondition)
		require.NotEmpty(t, cases.SavedGroupReferencesRemote.Feature)
		cases.SavedGroupReferencesRemote.EvalCondition.run("evalCondition", t)
		cases.SavedGroupReferencesRemote.Feature.run("feature", t)
	})
}

// stringifyTopLevelHashValue converts a non-string top-level "hashValue" in
// an ExperimentResult JSON blob to a string. The JS corpus stores hashValue with
// the raw attribute type, while ExperimentResult.HashValue is a string. Only
// the blob's own hashValue key is touched — nested values that happen to
// contain a hashValue key are left as-is.
func stringifyTopLevelHashValue(data []byte) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return data, err
	}
	raw, ok := obj["hashValue"]
	if !ok {
		return data, nil
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return data, nil
	}
	// A number is formatted like JS String(); any other non-string value
	// keeps its JSON text so the case fails on comparison instead of
	// aborting the decode of the whole file.
	text := string(raw)
	var num float64
	if json.Unmarshal(raw, &num) == nil {
		text = strconv.FormatFloat(num, 'f', -1, 64)
	}
	quoted, err := json.Marshal(text)
	if err != nil {
		return nil, err
	}
	obj["hashValue"] = quoted
	return json.Marshal(obj)
}

func (c evalConditionCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		attrs := value.Obj(c.Attrs)
		require.Equal(t, c.Res, c.Cond.Eval(attrs, c.Groups))
	})
}

func (c pruneConditionCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		res, err := PruneCondition(c.Cond, c.Attrs, c.SavedGroups)
		require.NoError(t, err)
		require.Equal(t, c.Expected, res)
	})
}

func (c reducePayloadCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		// The user's attributes take precedence over the global ones
		attrs := Attributes{}
		for k, v := range c.Input.GlobalAttributes {
			attrs[k] = v
		}
		for k, v := range c.Input.Attributes {
			attrs[k] = v
		}
		res, err := ReducePayload(c.Input.Payload, attrs, ReducePayloadOptions{
			Include:       c.Input.Include.filters(),
			Exclude:       c.Input.Exclude.filters(),
			Prerequisites: PrerequisiteMode(c.Input.Prerequisites),
		})
		require.NoError(t, err)
		require.JSONEq(t, string(c.Expected), string(res))
	})
}

func (c chooseVariationCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		require.Equal(t, c.Expected, chooseVariation(c.N, c.Ranges))
	})
}

func (c hashCase) test(t *testing.T) {
	name := fmt.Sprintf(`hash("%s","%s","%d")`, c.Seed, c.Value, c.Version)
	t.Run(name, func(t *testing.T) {
		require.Equal(t, c.Expected, hash(c.Seed, c.Value, c.Version))
	})
}

func (c runCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		client, err := c.Env.client()
		require.Nil(t, err)

		res := client.RunExperiment(context.TODO(), c.Exp)
		require.Equal(t, c.Value, res.Value)
		require.Equal(t, c.InExperiment, res.InExperiment)
		require.Equal(t, c.HashUsed, res.HashUsed)
	})
}

func (c featureCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		client, err := c.Env.client()
		require.Nil(t, err)

		res := client.EvalFeature(context.TODO(), c.FeatureName)
		var expected *FeatureResult
		if c.Expected != nil {
			expected = &c.Expected.FeatureResult
		}
		require.Equal(t, expected, res)
	})
}

func (c getBucketRangeCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		client, err := NewClient(context.TODO(), withSilentTestLogger())
		require.Nil(t, err)

		i := c.Inputs.val
		res := client.getBucketRanges(i.Num, i.Coverage, i.Weights)
		require.Equal(t, c.Expected, roundRanges(res))
	})
}

func (c getQueryStringOverrideCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		url, err := url.Parse(c.Url)
		require.Nil(t, err)
		res, ok := getQueryStringOverride(c.Key, url, c.NumVariations)
		if c.Expected == nil {
			require.False(t, ok)
		} else {
			require.True(t, ok)
			require.Equal(t, *c.Expected, res)
		}
	})
}

func (c inNamespaceCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		res := c.Namespace.inNamespace(c.Id)
		require.Equal(t, c.Expected, res)
	})
}

func (c getEqualWeightsCase) test(t *testing.T) {
	name := fmt.Sprintf(`("%v")`, c.NumVariations)
	t.Run(name, func(t *testing.T) {
		res := getEqualWeights(c.NumVariations)
		require.Equal(t, roundArr(c.Expected), roundArr(res))
	})
}

func (c decryptCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		res, err := decrypt(c.Encrypted, c.Key)
		if c.Expected != "" {
			require.Nil(t, err)
			require.Equal(t, c.Expected, res)
		} else {
			require.NotNil(t, err)
			require.Equal(t, "", res)
		}
	})
}

func (c stickyBucketTestCase) test(t *testing.T) {
	t.Run(c.Name, func(t *testing.T) {
		// Create and populate service
		service := NewInMemoryStickyBucketService()
		for _, assignment := range c.ExistingAssignments {
			err := service.SaveAssignments(&assignment)
			require.NoError(t, err)
		}

		// Create client
		client, err := c.Env.client()
		require.NoError(t, err)
		client.stickyBucketService = service
		client.stickyBucketAssignments = newStickyBucketCache(defaultStickyBucketCacheSize)

		// Evaluate feature
		result := client.EvalFeature(context.TODO(), c.FeatureName)

		// Check experiment result
		if c.Expected == nil {
			require.Nil(t, result.ExperimentResult)
			return
		}

		require.NotNil(t, result.ExperimentResult)
		exp := result.ExperimentResult
		expected := &c.Expected.ExperimentResult

		// Use a table of assertions
		assertions := []struct {
			name    string
			got     interface{}
			want    interface{}
			message string
		}{
			{"Value", exp.Value, expected.Value, "Value mismatch"},
			{"VariationId", exp.VariationId, expected.VariationId, "VariationId mismatch"},
			{"InExperiment", exp.InExperiment, expected.InExperiment, "InExperiment mismatch"},
			{"Key", exp.Key, expected.Key, "Key mismatch"},
			{"HashAttribute", exp.HashAttribute, expected.HashAttribute, "HashAttribute mismatch"},
			{"StickyBucketUsed", exp.StickyBucketUsed, expected.StickyBucketUsed, "StickyBucketUsed mismatch"},
		}

		for _, a := range assertions {
			require.Equal(t, a.want, a.got, a.message)
		}

		// Check assignments if expected
		if c.ExpectedAssignments != nil {
			for key, expectedDoc := range c.ExpectedAssignments {
				attributeName, attributeValue := parseKey(key)
				actualDoc, err := service.GetAssignments(attributeName, attributeValue)
				require.NoError(t, err)
				require.NotNil(t, actualDoc, "Missing document for %s", key)
				require.Equal(t, expectedDoc.Assignments, actualDoc.Assignments,
					"Assignment mismatch for %s", key)
			}
		}
	})
}

// Helper function to parse key (moved from parseAttributeKey)
func parseKey(key string) (string, string) {
	parts := strings.Split(key, "||")
	if len(parts) != 2 {
		return "", ""
	}
	return parts[0], parts[1]
}

func (e *env) client() (*Client, error) {
	client, err := NewClient(context.TODO(),
		WithAttributes(e.Attributes),
		WithForcedVariations(e.ForcedVariations),
		WithFeatures(e.Features),
		WithSavedGroups(e.SavedGroups),
		WithContextualBandits(e.ContextualBandits),
		WithRemoteGroupIds(e.RemoteGroupIds),
		withSilentTestLogger(),
	)
	if err != nil {
		return nil, err
	}

	if enabled := e.Enabled; enabled != nil {
		client, err = client.WithEnabled(*enabled)
		if err != nil {
			return nil, err
		}
	}

	if qaMode := e.QaMode; qaMode != nil {
		client, err = client.WithQaMode(*qaMode)
		if err != nil {
			return nil, err
		}
	}

	if url := e.Url; url != "" {
		client, err = client.WithUrl(url)
		if err != nil {
			return nil, err
		}
	}

	return client, nil
}

func withSilentTestLogger() ClientOption {
	return WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

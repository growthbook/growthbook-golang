package growthbook

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/growthbook/growthbook-golang/internal/condition"
	"github.com/growthbook/growthbook-golang/internal/value"
)

type evaluator struct {
	features FeatureMap
	// remoteFeaturesPending is set in remote-eval mode until features are
	// loaded. They are loaded on first use, so an evaluation that reads no
	// feature (an inline experiment without prerequisites) makes no request.
	remoteFeaturesPending bool
	savedGroups           condition.SavedGroups
	contextualBandits     ContextualBanditDefinitions
	interleavings         InterleavingDefinitions
	evaluated             stack[string]
	client                *Client
	ctx                   context.Context
	// conditionAttributes are the attributes targeting conditions see: the
	// client's, with its remote group ids
	conditionAttributes value.ObjValue

	// recordingExperiments / recordingFeatureUsage are false when nothing
	// consumes exposures / feature-usage reports, so evaluation skips that
	// bookkeeping.
	recordingExperiments  bool
	recordingFeatureUsage bool
	userCtx               *TrackingUserContext
	experiments           []TrackingData
	featureUsage          []featureUsage
	trackedExperiments    map[trackingKey]bool
	trackedFeatures       map[string]trackedValue
}

func (e *evaluator) evalFeature(key string) *FeatureResult {
	res := e.doEvalFeature(key)
	e.recordFeatureUsage(key, res)
	return res
}

// feature returns the definition of feature key, first loading the
// remote-evaluated features if they are still pending.
func (e *evaluator) feature(key string) *Feature {
	if e.remoteFeaturesPending {
		e.remoteFeaturesPending = false
		// Server-evaluated features for this client's attributes; none when
		// loading failed. This may make a network request.
		e.features = e.client.maybeLoadRemoteEval(e.ctx)
	}
	return e.features[key]
}

func (e *evaluator) doEvalFeature(key string) *FeatureResult {
	if e.evaluated.has(key) {
		return getFeatureResult(nil, CyclicPrerequisiteResultSource, "", nil, nil)
	}
	e.evaluated.push(key)
	defer e.evaluated.pop()

	feature := e.feature(key)
	if feature == nil {
		return getFeatureResult(nil, UnknownFeatureResultSource, "", nil, nil)
	}

	for _, rule := range feature.Rules {
		res := e.evalRule(key, &rule)
		if res != nil {
			return res
		}
	}

	return getFeatureResult(feature.DefaultValue, DefaultValueResultSource, "", nil, nil)
}

func (e *evaluator) runExperiment(exp *Experiment, featureId string) *ExperimentResult {
	if exp.ContextualBandit != nil {
		if len(exp.Ranges) > 0 {
			// Explicit ranges govern bucketing (step 9), so no truthful
			// propensity vector exists: drop the bandit metadata rather than
			// describe a distribution bucketing ignored. Bucketing itself is
			// untouched (same assignment as the JS SDK).
			exp.ContextualBandit = nil
		} else {
			// Resync reported propensities to the weights bucketing will
			// actually use — including equal weights when Weights is nil.
			// A no-op for payload-built bandit experiments, defense for
			// caller-built inline experiments.
			cb := *exp.ContextualBandit
			cb.VariationWeights = slices.Clone(normalizedWeights(len(exp.Variations), exp.Weights, e.client.logger))
			exp.ContextualBandit = &cb
		}
	}

	// 1. If experiment.variations has fewer than 2 variations, return getExperimentResult(experiment)
	if len(exp.Variations) < 2 {
		e.client.logger.DebugContext(e.ctx, "Invalid experiment", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 2. If context.enabled is false, return getExperimentResult(experiment)
	if !e.client.enabled {
		e.client.logger.DebugContext(e.ctx, "Client disabled", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 3. URL targeting applies before any force or sticky assignment.
	if len(exp.URLPatterns) > 0 {
		clientURL := ""
		if e.client.url != nil {
			clientURL = e.client.url.String()
		}
		if !isURLTargeted(clientURL, exp.URLPatterns) {
			e.client.logger.DebugContext(e.ctx, "Skip because of URL targeting", "id", exp.Key)
			return e.experimentResult(exp, -1, false, featureId, nil, false)
		}
	}

	// 4. If context.url exists
	if qsOverride, ok := getQueryStringOverride(exp.Key, e.client.url, len(exp.Variations)); ok {
		e.client.logger.DebugContext(e.ctx, "Force via querystring", "id", exp.Key, "variation", qsOverride)
		return e.experimentResult(exp, qsOverride, false, featureId, nil, false)
	}

	// 5. Return if forced via context
	if varId, ok := e.client.forcedVariations[exp.Key]; ok {
		e.client.logger.DebugContext(e.ctx, "Force via dev tools", "id", exp.Key, "variation", varId)
		return e.experimentResult(exp, varId, false, featureId, nil, false)
	}

	// 6. Stopped experiments only continue when they define Force.
	switch exp.Status {
	case StoppedStatus:
		if exp.Force == nil {
			e.client.logger.DebugContext(e.ctx, "Skip stopped experiment without force", "id", exp.Key)
			return e.experimentResult(exp, -1, false, featureId, nil, false)
		}
	case DraftStatus:
		e.client.logger.DebugContext(e.ctx, "Skip draft experiment", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 5. If experiment.active is set to false, return getExperimentResult(experiment)
	if !exp.getActive() {
		e.client.logger.DebugContext(e.ctx, "Skip experiment because it is inactive", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 6. Get the user hash value and return if empty
	hashAttribute, hashValue := e.getHashAttribute(exp.HashAttribute, e.stickyFallbackAttribute(exp.FallbackAttribute, exp.DisableStickyBucketing))
	if hashValue == "" {
		e.client.logger.DebugContext(e.ctx, "Skip experiment because of missing hashAttribute", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 6.5 If sticky bucketing is permitted, check to see if a sticky bucket value exists
	var stickyBucketFound bool = false
	var stickyBucketVariation int = -1
	var stickyBucketVersionBlocked bool = false

	if e.client.stickyBucketService != nil && !exp.DisableStickyBucketing {
		// Transform attributeValue to a map entry
		attributes := make(map[string]string)
		attributes[hashAttribute] = hashValue

		// Also look up the fallback doc. JS resolves it with
		// getHashAttribute(ctx, expFallbackAttribute) (sdk-js core.ts
		// getStickyBucketAssignments), so without a fallbackAttribute it reads
		// the "id" doc, and an unusable value reads no doc, never a degenerate
		// key like "anonymousId||0". The hash attribute's doc wins on conflicts.
		stickyFallback := exp.FallbackAttribute
		if stickyFallback == "" {
			stickyFallback = "id"
		}
		if stickyFallback != hashAttribute {
			if fallbackValue, ok := hashString(e.client.attributes[stickyFallback]); ok {
				attributes[stickyFallback] = fallbackValue
			}
		}

		// Merge with client sticky bucket attributes
		if e.client.stickyBucketAttributes != nil {
			for k, v := range e.client.stickyBucketAttributes {
				// Don't overwrite existing attributes
				if _, exists := attributes[k]; !exists {
					attributes[k] = v
				}
			}
		}

		stickyResult, err := getStickyBucketVariation(
			exp.Key,
			exp.BucketVersion,
			exp.MinBucketVersion,
			exp.Meta,
			e.client.stickyBucketService,
			hashAttribute,
			stickyFallback,
			attributes,
			e.client.stickyBucketAssignments,
		)

		if err == nil {
			stickyBucketFound = stickyResult.Variation >= 0
			stickyBucketVariation = stickyResult.Variation
			stickyBucketVersionBlocked = stickyResult.VersionIsBlocked
		}
	}

	// Skip steps 7-8 if we found a sticky bucket or version is blocked
	if stickyBucketFound {
		e.client.logger.DebugContext(e.ctx, "Found sticky bucket for experiment. Assigning sticky variation", "id", exp.Key, "variation", stickyBucketVariation)
	}

	if stickyBucketVersionBlocked {
		e.client.logger.DebugContext(e.ctx, "Skip experiment because sticky bucket version is blocked", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, true)
	}

	if !stickyBucketFound {
		// 7. Apply filters and namespace
		if len(exp.Filters) > 0 {
			if e.isFilteredOut(exp.Filters) {
				e.client.logger.DebugContext(e.ctx, "Skip because of filters", "id", exp.Key)
				return e.experimentResult(exp, -1, false, featureId, nil, false)
			}
		} else if exp.Namespace != nil && !exp.Namespace.inNamespace(hashValue) {
			e.client.logger.DebugContext(e.ctx, "Skip because of namespace", "id", exp.Key)
			return e.experimentResult(exp, -1, false, featureId, nil, false)
		}

		// 7.5. If experiment has an include property - include is deprecated property. Hence skipping this step.

		// 8 Return if any conditions are not met, return
		if !exp.Condition.Eval(e.conditionAttributes, e.savedGroups) {
			e.client.logger.DebugContext(e.ctx, "Skip because of condition exp", "id", exp.Key)
			return e.experimentResult(exp, -1, false, featureId, nil, false)
		}

		// # 8.05 Exclude if parent conditions are not met
		// 8.1 If experiment.parentConditions is set (prerequisites), return if any of them evaluate to false. See the corresponding logic in
		if len(exp.ParentConditions) > 0 {
			for _, parent := range exp.ParentConditions {
				res := e.evalFeature(parent.Id)
				if res == nil {
					e.client.logger.DebugContext(e.ctx, "Skip because of prerequisite fails", "id", exp.Key)
					return e.experimentResult(exp, -1, false, featureId, nil, false)
				}

				if res.Source == CyclicPrerequisiteResultSource {
					e.client.logger.DebugContext(e.ctx, "Skip experiment because of cyclic prerequisite", "id", exp.Key)
					return e.experimentResult(exp, -1, false, featureId, nil, false)
				}

				evalObj := value.ObjValue{"value": value.New(res.Value)}
				evaled := parent.Condition.Eval(evalObj, e.savedGroups)
				if !evaled {
					e.client.logger.DebugContext(e.ctx, "Skip because of prerequisite evaluation fails", "id", exp.Key)
					return e.experimentResult(exp, -1, false, featureId, nil, false)
				}
			}
		}

		// 8.2 Legacy groups: experiment requires the user to belong to at least one named group.
		if len(exp.Groups) > 0 && !hasMatchingGroup(exp.Groups, e.client.groups) {
			e.client.logger.DebugContext(e.ctx, "Skip because of group targeting", "id", exp.Key)
			return e.experimentResult(exp, -1, false, featureId, nil, false)
		}

	}
	// 8.3 Legacy: experiment url targeting.
	if exp.URL != "" && !isLegacyURLTargeted(e.client.url, exp.URL) {
		e.client.logger.DebugContext(e.ctx, "Skip because of legacy URL targeting", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 9 Choose a variation - If a sticky bucket value exists, use it.
	n := hash(exp.getSeed(), hashValue, if0(exp.HashVersion, 1))
	if n == nil {
		e.client.logger.DebugContext(e.ctx, "Skip because of invalid hash version", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 9.2 Else, calculate bucket ranges for the variations and choose one
	if !stickyBucketFound {
		ranges := exp.Ranges
		if len(exp.Ranges) == 0 {
			ranges = e.client.getBucketRanges(len(exp.Variations), exp.getCoverage(), exp.Weights)
		}
		stickyBucketVariation = chooseVariation(*n, ranges)
	}

	// # Unenroll if any prior sticky buckets are blocked by version
	if stickyBucketVersionBlocked {
		e.client.logger.DebugContext(e.ctx, "Skip experiment because sticky bucket version is blocked", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, true)
	}

	// 10. If assigned == -1, return getExperimentResult(experiment)
	if stickyBucketVariation < 0 {
		e.client.logger.DebugContext(e.ctx, "Skip because of coverage", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 11. If experiment has a forced variation, return
	if exp.Force != nil {
		e.client.logger.DebugContext(e.ctx, "Force variation", "id", exp.Key, "variation", *exp.Force)
		return e.experimentResult(exp, *exp.Force, false, featureId, nil, false)
	}

	// 12. If context.qaMode, return getExperimentResult(experiment)
	if e.client.qaMode {
		e.client.logger.DebugContext(e.ctx, "Skip because of QA mode", "id", exp.Key)
		return e.experimentResult(exp, -1, false, featureId, nil, false)
	}

	// 13. Build the result object
	result := e.experimentResult(exp, stickyBucketVariation, true, featureId, n, stickyBucketFound)

	// 13.5 Save sticky bucket assignment if in experiment and sticky bucketing is enabled.
	// saveStickyBucketAssignment short-circuits from the client cache when
	// the primary doc already holds this assignment; the check must be
	// against the primary doc, not the sticky match, because a match found
	// via the fallback doc still needs upgrading into the hash-attribute doc.
	if e.client.stickyBucketService != nil && !exp.DisableStickyBucketing && result.InExperiment {
		// Create the sticky bucket assignment and save it
		saveStickyBucketAssignment(
			exp.Key,
			exp.BucketVersion,
			result.VariationId,
			result.Key,
			e.client.stickyBucketService,
			hashAttribute,
			hashValue,
			e.client.stickyBucketAssignments,
		)
	}

	return result
}

func (e *evaluator) experimentResult(
	exp *Experiment,
	variationId int,
	hashUsed bool,
	featureId string,
	bucket *float64,
	isStickyBucketUsed bool,
) *ExperimentResult {
	result := e.getExperimentResult(exp, variationId, hashUsed, featureId, bucket, isStickyBucketUsed)
	// The result is the truth for bandit attribution: when it carries no
	// leaf (forced, QA, sticky-bucketed, not included), the experiment must
	// not claim one either. The experiment is evaluator-owned on every path
	// (evalRule builds it; RunExperiment copies the caller's), so this
	// single strip covers subscribers, tracking snapshots, and the returned
	// FeatureResult alike — matching the JS SDK, which deletes
	// experiment.contextualBandit before onExperimentEval.
	if exp.ContextualBandit != nil && result.LeafId == nil {
		exp.ContextualBandit = nil
	}
	// Record the assignment for reporting BEFORE notifying subscribers:
	// subscriber code runs mid-evaluation on the live experiment and result,
	// and must not be able to alter what the tracking pipeline reports.
	// HashUsed is true only on the hashed-assignment path (step 14) — forced
	// variations and overrides are deliberately not recorded; passthrough
	// and sticky assignments are.
	if result.InExperiment && result.HashUsed {
		e.recordExperiment(exp, result)
	}
	if featureId != "" && e.client.data.subscribers.hasSubscribers() {
		e.client.notifySubscribers(e.ctx, exp, result)
	}
	return result
}

func (e *evaluator) getExperimentResult(
	exp *Experiment,
	variationId int,
	hashUsed bool,
	featureId string,
	bucket *float64,
	isStickyBucketUsed bool,
) *ExperimentResult {
	inExperiment := true

	if variationId < 0 || variationId >= len(exp.Variations) {
		variationId = 0
		inExperiment = false
	}

	hashAttribute, hashValue := e.getHashAttribute(exp.HashAttribute, e.stickyFallbackAttribute(exp.FallbackAttribute, exp.DisableStickyBucketing))

	var meta *VariationMeta
	if variationId >= 0 && variationId < len(exp.Meta) {
		meta = &exp.Meta[variationId]
	}

	key := fmt.Sprint(variationId)
	if meta != nil && meta.Key != "" {
		key = meta.Key
	}

	var value FeatureValue
	if variationId < len(exp.Variations) {
		value = exp.Variations[variationId]
	}

	res := ExperimentResult{
		Key:              key,
		FeatureId:        featureId,
		InExperiment:     inExperiment,
		HashUsed:         hashUsed,
		VariationId:      variationId,
		Value:            value,
		HashAttribute:    hashAttribute,
		HashValue:        hashValue,
		Bucket:           bucket,
		StickyBucketUsed: isStickyBucketUsed,
	}

	if meta != nil {
		res.Name = meta.Name
		res.Passthrough = meta.Passthrough
	}

	// A sticky-bucketed assignment did not use the leaf weights, so
	// reporting them would corrupt the bandit's propensity estimates.
	if cb := exp.ContextualBandit; cb != nil && hashUsed && inExperiment && !isStickyBucketUsed {
		leafId := cb.LeafId
		res.LeafId = &leafId
		// Clone: the result and the experiment's assignment go to independent
		// consumers (callbacks, subscribers, the caller); one mutating its
		// slice must not skew the propensities another observes.
		res.VariationWeights = slices.Clone(cb.VariationWeights)
		res.BanditVersion = clonedBanditVersion(cb.BanditVersion)
	}

	return &res
}

func (e *evaluator) evalRule(featureId string, rule *FeatureRule) *FeatureResult {
	if len(rule.ParentConditions) > 0 {
		for _, parent := range rule.ParentConditions {
			res := e.evalFeature(parent.Id)
			if res == nil {
				return nil
			}

			if res.Source == CyclicPrerequisiteResultSource {
				return res
			}

			evalObj := value.ObjValue{"value": value.New(res.Value)}
			evaled := parent.Condition.Eval(evalObj, e.savedGroups)
			if !evaled {
				if parent.Gate {
					return getFeatureResult(nil, PrerequisiteResultSource, "", nil, nil)
				}
				return nil
			}
		}
	}

	if e.isFilteredOut(rule.Filters) {
		return nil
	}

	if rule.forcePresent || rule.Force != nil {
		if !rule.Condition.Eval(e.conditionAttributes, e.savedGroups) {
			return nil
		}

		if !e.isIncludedInRollout(featureId, rule) {
			return nil
		}

		// A remotely evaluated experiment: the server assigned a variation
		// without knowing this client is disabled or in QA mode, where
		// runExperiment puts the user in no variation. Skip the rule like a
		// local experiment rule the user is not in, so the feature falls
		// through to its later rules or default, and nothing is tracked.
		if len(rule.Tracks) > 0 && (!e.client.enabled || e.client.qaMode) {
			return nil
		}

		// Otherwise report the assignments the server made (JS SDK parity,
		// core.ts evalFeature fires onExperimentViewed for each of
		// rule.tracks).
		for _, t := range rule.Tracks {
			if t.Experiment != nil && t.Result != nil {
				e.recordExperiment(t.Experiment, t.Result)
			}
		}

		return getFeatureResult(rule.Force, ForceResultSource, rule.Id, nil, nil)
	}

	if len(rule.Variations) == 0 && rule.ContextualVariations == nil {
		return nil
	}

	exp := experimentFromFeatureRule(featureId, rule)
	if rule.ContextualBanditRef != "" {
		e.buildContextualBanditExperiment(exp, rule.ContextualBanditRef, featureId)
	}
	res := e.runExperiment(exp, featureId)
	if !res.InExperiment || res.Passthrough {
		return nil
	}

	return getFeatureResult(res.Value, ExperimentResultSource, rule.Id, exp, res)
}

func (e *evaluator) isIncludedInRollout(featureId string, rule *FeatureRule) bool {
	if rule == nil {
		return true
	}

	if rule.Coverage == nil && rule.Range == nil {
		return true
	}

	if rule.Range == nil && *rule.Coverage == 0.0 {
		return false
	}

	_, hashValue := e.getHashAttribute(rule.HashAttribute, e.stickyFallbackAttribute(rule.FallbackAttribute, rule.DisableStickyBucketing))
	if hashValue == "" {
		return false
	}

	seed := rule.Seed
	if seed == "" {
		seed = featureId
	}
	n := hash(seed, hashValue, if0(rule.HashVersion, 1))
	if n == nil {
		return false
	}

	if rule.Range != nil {
		return rule.Range.InRange(*n)
	}

	// Half-open, like InRange: a coverage of k/10000 includes exactly k of
	// hash v2's 10000 buckets
	if rule.Coverage != nil {
		return *n < *rule.Coverage
	}

	return true
}

// stickyFallbackAttribute mirrors the JS SDK (sdk-js core.ts evalFeature /
// runExperiment): a fallbackAttribute is only consulted when a sticky bucket
// service is configured and sticky bucketing isn't disabled for the rule or
// experiment.
func (e *evaluator) stickyFallbackAttribute(fallback string, disableStickyBucketing bool) string {
	if e.client.stickyBucketService != nil && !disableStickyBucketing {
		return fallback
	}
	return ""
}

func (e *evaluator) isFilteredOut(filters []Filter) bool {
	for _, filter := range filters {
		_, hashValue := e.getHashAttribute(filter.Attribute, "")
		if hashValue == "" {
			return true
		}

		hash := hash(filter.Seed, hashValue, if0(filter.HashVersion, 2))
		if hash == nil {
			return true
		}
		if chooseVariation(*hash, filter.Ranges) == -1 {
			return true
		}
	}
	return false
}

func hasMatchingGroup(expGroups []string, userGroups map[string]bool) bool {
	for _, g := range expGroups {
		if userGroups[g] {
			return true
		}
	}
	return false
}

// getHashAttribute mirrors the JS SDK's getHashAttribute (sdk-js core.ts):
// only a non-empty string or a finite, non-zero number is usable; anything
// else counts as missing and triggers the fallback attribute (or skips the
// rule).
func (e *evaluator) getHashAttribute(key string, fallback string) (string, string) {
	if key == "" {
		key = "id"
	}

	if hashValue, ok := hashString(e.client.attributes[key]); ok {
		return key, hashValue
	}

	if fallback != "" {
		if hashValue, ok := hashString(e.client.attributes[fallback]); ok {
			return fallback, hashValue
		}
	}

	return key, ""
}

// hashString returns the string a hash attribute value is hashed as, and
// false when the value is unusable: booleans, null, "", 0, NaN, infinities,
// arrays, objects and missing values.
func hashString(v value.Value) (string, bool) {
	switch v := v.(type) {
	case value.StrValue:
		return string(v), v != ""
	case value.NumValue:
		n := float64(v)
		if n == 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return "", false
		}
		return v.String(), true
	default:
		return "", false
	}
}

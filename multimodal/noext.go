//go:build noext

package multimodal

// MultiModalStrategy identifies the physical execution operator selected by the
// unified 4-modality cost planner. Disabled in noext builds.
type MultiModalStrategy uint8

func (MultiModalStrategy) String() string { return "Disabled" }

type MultiModalQuerySpec struct{}
type MultiModalCostParams struct{}
type MultiModalPlanChoice struct {
	Strategy   MultiModalStrategy
	ChosenCost float64
}

func DefaultMultiModalCostParams() MultiModalCostParams { return MultiModalCostParams{} }
func PlanMultiModal(_ MultiModalQuerySpec, _ MultiModalCostParams) MultiModalPlanChoice {
	return MultiModalPlanChoice{}
}

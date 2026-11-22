package raw

// Accès de test aux seuils de décision.
func DecisionSize() int    { return decisionSize }
func MaxStatusBuffer() int { return maxStatusBuffer }
func SetThresholds(decision, maxStatus int) {
	decisionSize, maxStatusBuffer = decision, maxStatus
}

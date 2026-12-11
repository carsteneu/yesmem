package proxy

// applyOpenCodeSystemPrompt replaces the opencode system prompt with the filled
// template and re-appends the blocks opencode renders into that same message,
// in their original order: without them extractSkillBlock and
// extractCodeModeBlock are the only preservation there is. Returns the sizes
// the CUSTOM-SYSTEM log line reports.
func (s *Server) applyOpenCodeSystemPrompt(anthReq map[string]any, modelID string) (total, codeMode, skills int) {
	codeModeBlock := extractCodeModeBlock(anthReq)
	skillBlock := extractSkillBlock(anthReq)
	codeMode = len(codeModeBlock)
	skills = len(skillBlock)

	workDir := extractWorkingDirectory(anthReq)
	tplCtx := buildSystemContext(buildSystemContextOpts{
		WorkingDir:       workDir,
		ModelID:          modelID,
		ModelDisplayName: modelDisplayName(modelID),
		HostAgentName:    "OpenCode",
	})
	tpl := s.resolveSystemTemplateForDir(workDir, modelID)
	if tpl == nil {
		tpl = s.customSystemPrompt
	}

	filled := fillSystemTemplate(tpl, tplCtx)
	filled = append(filled, []byte(codeModeBlock)...)
	filled = append(filled, []byte(skillBlock)...)
	replaceFirstSystemBlock(anthReq, string(filled))
	return len(filled), codeMode, skills
}

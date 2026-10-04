package agent

import (
	"bufio"
	"encoding/xml"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillInfo describes a single discovered skill.
type SkillInfo struct {
	Name        string
	Path        string
	Description string
}

type skillsPlugin struct {
	// dirs is scanned in order; later directories win on name collisions.
	dirs []string
}

// NewSkillsPlugin scans <loamPath>/skills and <workspace>/.agents/skills for
// SKILL.md-described skills (see spec 5). The result is the union of both
// directories; when the same skill name exists in both, the
// <workspace>/.agents/skills version wins.
func NewSkillsPlugin(workspace, loamPath string) *Plugin {
	sp := &skillsPlugin{
		dirs: []string{
			filepath.Join(loamPath, "skills"),
			filepath.Join(workspace, ".agents", "skills"),
		},
	}
	return &Plugin{Prompt: sp.Prompt}
}

func (sl *skillsPlugin) Prompt() string {
	skills := sl.List()
	if len(skills) == 0 {
		return ""
	}

	type xmlSkill struct {
		XMLName     xml.Name `xml:"skill"`
		Name        string   `xml:"name"`
		Description string   `xml:"description"`
		Location    string   `xml:"location"`
	}
	xmlSkills := struct {
		XMLName xml.Name   `xml:"available_skills"`
		Skill   []xmlSkill `xml:"skill"`
	}{}
	for _, skill := range skills {
		xmlSkills.Skill = append(xmlSkills.Skill, xmlSkill{
			Name:        skill.Name,
			Description: skill.Description,
			Location:    filepath.Join(skill.Path, "SKILL.md"),
		})
	}
	b, _ := xml.Marshal(xmlSkills)
	prompts := []string{
		"# Skills",
		"The following skills provide specialized instructions for specific tasks.",
		"Read a skill's file when the task matches its description.",
		"When a skill file references a relative path, resolve it against the skill directory (parent of SKILL.md / dirname of the path) and use that absolute path in tool commands.",
		"If you encounter a need that your existing skills cannot meet, identify the gaps in your abilities and develop a new skill to fill those gaps.",
		"",
		string(b),
	}
	return strings.Join(prompts, "\n")
}

// List returns the union of skills found across all configured directories,
// deduplicated by name with later directories overriding earlier ones.
func (sl *skillsPlugin) List() []SkillInfo {
	byName := map[string]SkillInfo{}
	for _, dir := range sl.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if info, ok := readSkillInfo(dir, e.Name()); ok {
				byName[info.Name] = info
			}
		}
	}
	skills := make([]SkillInfo, 0, len(byName))
	for _, info := range byName {
		skills = append(skills, info)
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	return skills
}

func readSkillInfo(dir, name string) (SkillInfo, bool) {
	skillPath := filepath.Join(dir, name)
	mdPath := filepath.Join(skillPath, "SKILL.md")
	frontmatter, _ := extractSkillMD(mdPath, false)
	if frontmatter == "" {
		return SkillInfo{}, false
	}

	meta := parseSimpleYAML(frontmatter)
	if meta == nil || meta["description"] == "" {
		return SkillInfo{}, false
	}

	return SkillInfo{Name: name, Path: skillPath, Description: meta["description"]}, true
}

// parseSimpleYAML parses simple key: value YAML format.
// Example: name: github\ndescription: "..."
func parseSimpleYAML(content string) map[string]string {
	result := make(map[string]string)
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			value := strings.TrimSpace(parts[1])
			value = strings.Trim(value, "\"'")
			result[key] = value
		}
	}
	return result
}

// extractSkillMD splits a SKILL.md file into its YAML frontmatter (between
// the first pair of "---" lines) and, optionally, the remaining body.
func extractSkillMD(filePath string, extractContent bool) (string, string) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", ""
	}
	defer file.Close()

	headerSs := strings.Builder{}
	scanner := bufio.NewScanner(file)
	isFirst := true
	for scanner.Scan() {
		line := scanner.Text()
		if line == "---" {
			if isFirst {
				isFirst = false
			} else {
				break
			}
		} else {
			headerSs.WriteString(line)
			headerSs.WriteString("\n")
		}
	}
	scannerErr := scanner.Err()
	if scannerErr != nil {
		return "", ""
	}

	contentSs := strings.Builder{}
	if extractContent {
		for scanner.Scan() {
			contentSs.WriteString(scanner.Text())
			contentSs.WriteString("\n")
		}
	}
	return headerSs.String(), contentSs.String()
}

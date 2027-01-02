package policy

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

// DeriveProjectProfiles copies trusted templates without accepting resource
// settings from the project. Registration and approval are separate concerns.
// The identity must be the digest of a verified canonical project manifest.
func DeriveProjectProfiles(identity string, workspace, validator Profile, workspaceImage, validatorImage string) (Profile, Profile, error) {
	if !validHex(identity) || identity == strings.Repeat("0", 64) || workspace.WorkspaceTTLSeconds == 0 || validator.WorkspaceTTLSeconds != 0 || validator.FixedCommand == "" || workspace.Runtime != validator.Runtime || workspaceImage == validatorImage {
		return Profile{}, Profile{}, ErrDenied
	}
	if workspace.validate() != nil || validator.validate() != nil {
		return Profile{}, Profile{}, ErrDenied
	}
	workspace.ID = "project-workspace"
	validator.ID = "project-validator"
	workspace.ImageDigest = workspaceImage
	validator.ImageDigest = validatorImage
	// Include every effective setting in the version identity.
	raw, err := json.Marshal(struct {
		Manifest             string
		Workspace, Validator Profile
	}{identity, workspace, validator})
	if err != nil {
		return Profile{}, Profile{}, err
	}
	key := sha256.Sum256(raw)
	workspace.ID = fmt.Sprintf("project-w-%x", key[:24])
	validator.ID = fmt.Sprintf("project-v-%x", key[:24])
	if workspace.validate() != nil || validator.validate() != nil || workspaceImage == "sha256:"+strings.Repeat("0", 64) || validatorImage == "sha256:"+strings.Repeat("0", 64) {
		return Profile{}, Profile{}, ErrDenied
	}
	return workspace, validator, nil
}

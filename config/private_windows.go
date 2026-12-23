package config

import (
	"strings"

	"golang.org/x/sys/windows"
)

// restrictToOwner replaces the folder's access list with full control for the
// current user, SYSTEM and Administrators, for the folder and everything
// created in it. P in the list stops the parent folder's entries from being
// inherited.
func restrictToOwner(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// sharedAccounts are the groups that stand for other accounts of the
// computer, as security descriptor strings write them: Everyone, Users,
// Authenticated Users, Guests, Interactive and Network.
var sharedAccounts = []string{"WD", "BU", "AU", "BG", "IU", "NU"}

// readableByOthers reports whether the access list of path lets one of
// sharedAccounts in. A file without an access list (a FAT drive) is open to
// everyone.
func readableByOthers(path string) bool {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	if dacl, _, err := sd.DACL(); err != nil || dacl == nil {
		return true
	}
	for _, ace := range strings.Split(sd.String(), "(")[1:] {
		fields := strings.Split(strings.TrimSuffix(ace, ")"), ";")
		if len(fields) < 6 || fields[0] != "A" {
			continue
		}
		for _, account := range sharedAccounts {
			if strings.TrimSuffix(fields[5], ")") == account {
				return true
			}
		}
	}
	return false
}

// restrictHowTo names accounts by SID: account names are translated on some
// Windows versions, and %USERNAME% means nothing to PowerShell.
func restrictHowTo(dir string) string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "Allow only your own account to read " + dir
	}
	return `Run: icacls "` + dir + `" /inheritance:r /grant:r "*` + user.User.Sid.String() + `:(OI)(CI)F" "*S-1-5-18:(OI)(CI)F"`
}

// syncDir does nothing: Windows can't flush a folder, and writes the entry of
// a flushed file with it.
func syncDir(string) {}

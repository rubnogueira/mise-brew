package brewfile

import "testing"

// Cases from Homebrew's test/bundle/brewfile_spec.rb.
func TestPathLikeHomebrew(t *testing.T) {
	type env map[string]string
	cases := []struct {
		name          string
		file          string
		global, dash  bool
		env           env
		files, dirs   []string
		want, wantErr string
	}{
		{name: "relative --file", file: "path/to/Brewfile", env: env{"HOMEBREW_BUNDLE_FILE": "/path/to/Brewfile"}, want: "/cwd/path/to/Brewfile"},
		{name: "absolute --file", file: "/tmp/random_file", want: "/tmp/random_file"},
		{name: "--file=-", file: "-", env: env{"HOMEBREW_BUNDLE_FILE": "/x"}, want: "/dev/stdin"},
		{name: "--file=- for dump", file: "-", dash: true, want: "/dev/stdout"},
		{name: "--global", global: true, want: "/home/u/.Brewfile"},
		{name: "--global wins over --file", global: true, file: "x", want: "/home/u/.Brewfile"},
		{name: "--global with GLOBAL env", global: true, env: env{"HOMEBREW_BUNDLE_FILE_GLOBAL": "/g/Brewfile"}, want: "/g/Brewfile"},
		{name: "--global with HOMEBREW_BUNDLE_FILE", global: true, env: env{"HOMEBREW_BUNDLE_FILE": "/x"}, wantErr: "'HOMEBREW_BUNDLE_FILE' cannot be specified with '--global'"},
		{name: "--global, user config Brewfile", global: true, dirs: []string{"/home/u/.homebrew"}, files: []string{"/home/u/.homebrew/Brewfile", "/home/u/.Brewfile"}, want: "/home/u/.homebrew/Brewfile"},
		{name: "--global, empty user config dir", global: true, dirs: []string{"/home/u/.homebrew"}, want: "/home/u/.homebrew/Brewfile"},
		{name: "--global, empty user config dir and ~/.Brewfile", global: true, dirs: []string{"/home/u/.homebrew"}, files: []string{"/home/u/.Brewfile"}, want: "/home/u/.Brewfile"},
		{name: "--global, XDG config home", global: true, env: env{"XDG_CONFIG_HOME": "/xdg"}, dirs: []string{"/xdg/homebrew"}, want: "/xdg/homebrew/Brewfile"},
		{name: "HOMEBREW_BUNDLE_FILE", env: env{"HOMEBREW_BUNDLE_FILE": "/path/to/Brewfile"}, want: "/path/to/Brewfile"},
		{name: "default", want: "/cwd/Brewfile"},
	}
	for _, c := range cases {
		set := func(l []string) func(string) bool {
			return func(p string) bool {
				for _, x := range l {
					if x == p {
						return true
					}
				}
				return false
			}
		}
		got, err := Path(PathOptions{
			File: c.file, Global: c.global, DashWritesToStdout: c.dash,
			Getenv: func(k string) string { return c.env[k] }, Home: "/home/u", Cwd: "/cwd",
			FileExist: set(append(c.files, c.dirs...)), DirExist: set(c.dirs),
		})
		switch {
		case c.wantErr != "":
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("%s: err %v, want %q", c.name, err, c.wantErr)
			}
		case err != nil || got != c.want:
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}

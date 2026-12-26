package reboot

import "testing"

func TestSplitKernelRelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		release string
		version string
		flavor  string
	}{
		{release: "5.15.0-10-generic", version: "5.15.0-10", flavor: "generic"},
		{release: "6.8.0-51-generic-64k", version: "6.8.0-51", flavor: "generic-64k"},
		{release: "6.4.1+deb12-amd64", version: "6.4.1+deb12", flavor: "amd64"},
		{release: "6.1.0-28-cloud-amd64", version: "6.1.0-28", flavor: "cloud-amd64"},
		{release: "6.2.0-14+deb12u1-arm64", version: "6.2.0-14+deb12u1", flavor: "arm64"},
		{release: "6.3.0-0.deb12.21-s390x", version: "6.3.0-0.deb12.21", flavor: "s390x"},
		{release: "6.5.0-11-686", version: "6.5.0-11", flavor: "686"},
		{release: "6.6.0-12-686-pae", version: "6.6.0-12", flavor: "686-pae"},
		{release: "6.7.0-13-64k", version: "6.7.0-13", flavor: "64k"},
		{release: "6.12.0-686", version: "6.12.0", flavor: "686"},
		{release: "6.13.0-64k", version: "6.13.0", flavor: "64k"},
		{release: "6.16.0-rc1-riscv64", version: "6.16.0~rc1", flavor: "riscv64"},
		{release: "6.16.0-rc2+-ppc64el", version: "6.16.0~rc2+", flavor: "ppc64el"},
		{release: "6.12.0-rc1", version: "6.12.0~rc1"},
		{release: "6.17.0-rc-amd64", version: "6.17.0", flavor: "rc-amd64"},
		{release: "6.17.0-rc1a-amd64", version: "6.17.0", flavor: "rc1a-amd64"},
		{release: "6.2.0", version: "6.2.0"},
		{release: "6.3.0-", version: "6.3.0"},
	}

	for _, tc := range tests {
		t.Run(tc.release, func(t *testing.T) {
			t.Parallel()

			ver, flavor := splitKernelRelease(tc.release)
			if ver != tc.version || flavor != tc.flavor {
				t.Fatalf("expected (%q, %q), got (%q, %q)", tc.version, tc.flavor, ver, flavor)
			}
		})
	}
}

func TestCompareDebianVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		a    string
		b    string
		want int
	}{
		{a: "7.0.0-56", b: "7.0.0-48", want: 1},
		{a: "7.0.0-100", b: "7.0.0-57", want: 1},
		{a: "6.12.122+deb13", b: "6.12.121+deb13", want: 1},
		{a: "6.12.12", b: "6.12.9", want: 1},
		{a: "6.9.10~rc1", b: "6.9.10", want: -1},
		{a: "6.9.11+deb12", b: "6.9.11", want: 1},
		{a: "7.0.0-0049", b: "7.0.0-49", want: 0},
		{a: "9999999999999999999999", b: "9999999999999999999998", want: 1},
		{a: "6.8.7a", b: "6.8.7+", want: -1},
		{a: "6.5.4", b: "6.5.4", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.a+"_vs_"+tc.b, func(t *testing.T) {
			t.Parallel()

			if got := compareDebianVersion(tc.a, tc.b); got != tc.want {
				t.Fatalf("compareDebianVersion(%q, %q): expected %d, got %d", tc.a, tc.b, tc.want, got)
			}
		})
	}
}

func TestCompareKernelReleasesAndIgnoredSuffixes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		a    string
		b    string
		want int
	}{
		{a: "6.18.0-rc1-arm64", b: "6.18.0-rc2-arm64", want: -1},
		{a: "6.19.0-rc2-arm64", b: "6.19.0-arm64", want: -1},
		{a: "6.20.0-arm64", b: "6.20.0-rc2-arm64", want: 1},
	} {
		if got := compareKernelReleases(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareKernelReleases(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}

	for _, tc := range []struct {
		candidate string
		ignored   bool
	}{
		{candidate: "6.12.0.old", ignored: true},
		{candidate: "6.12.0.bak", ignored: true},
		{candidate: "6.12.0.orig", ignored: true},
		{candidate: "6.12.0~", ignored: true},
		{candidate: "6.12.0.dpkg-tmp", ignored: true},
		{candidate: "6.12.0.dpkg-new", ignored: true},
		{candidate: "6.12.0.ucf-old", ignored: true},
		{candidate: "6.12.0-rc1-amd64", ignored: false},
		{candidate: "6.12.0+deb13-amd64", ignored: false},
	} {
		if got := hasIgnoredKernelSuffix(tc.candidate); got != tc.ignored {
			t.Fatalf("hasIgnoredKernelSuffix(%q) = %v, want %v", tc.candidate, got, tc.ignored)
		}
	}
}

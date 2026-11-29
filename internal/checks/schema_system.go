package checks

// Ported from system_recommendations, get_system_info, get_fs_info, get_kernel_info, cpu_cores,
// is_docker, is_virtual_machine, get_os_release and get_other_process_memory of MySQLTuner-perl.
// Everything is read from /proc, /sys and /etc; no command runs.

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// SystemCheck looks at the host the server runs on: CPU, RAM, other processes, disk space,
// inodes and kernel settings. It runs only when the server is on this host.
type SystemCheck struct{}

func init() { register(SystemCheck{}) }

func (SystemCheck) Name() string { return "system" }

const (
	sysDocVM = "https://docs.kernel.org/admin-guide/sysctl/vm.html"
	sysDocFS = "https://docs.kernel.org/admin-guide/sysctl/fs.html"
)

// sysRAM is the RAM size test of system_recommendations. It needs the memory size.
func sysRAM(p *Probe, section string) []mytuner.Advice {
	if !p.MemoryKnown {
		return nil
	}
	if h := p.Host; h != nil && h.MemTotal > 0 {
		fix := "Give the server 1.5 to 2 GB of memory or more."
		if h.MemLimit > 0 && h.MemLimit == h.Budget {
			fix = "Raise the memory limit of the server cgroup or container to 1.5 to 2 GB or more."
		}
		if p.PhysicalMemory >= 1.5*1024*1024*1024 {
			return []mytuner.Advice{{ID: "system.ram-ok", Level: mytuner.OK, Section: section,
				Title: "RAM", Message: fmt.Sprintf("The memory budget of the server is %s, at least 1.5 GB.", hrBytes(p.PhysicalMemory))}}
		}
		return []mytuner.Advice{{ID: "system.low-ram", Level: mytuner.Warn, Section: section,
			Title:   "Less than 1.5 GB of memory",
			Message: fmt.Sprintf("The memory budget of the server is %s, less than 1.5 GB.", hrBytes(p.PhysicalMemory)),
			Detail:  fix}}
	}
	if p.PhysicalMemory >= 1.5*1024*1024*1024 {
		return []mytuner.Advice{{ID: "system.ram-ok", Level: mytuner.OK, Section: section,
			Title: "RAM", Message: fmt.Sprintf("The host has %s of RAM, at least 1.5 GB.", hrBytes(p.PhysicalMemory))}}
	}
	return []mytuner.Advice{{ID: "system.low-ram", Level: mytuner.Warn, Section: section,
		Title:   "Less than 1.5 GB of RAM",
		Message: fmt.Sprintf("The host has %s of RAM, less than 1.5 GB.", hrBytes(p.PhysicalMemory)),
		Detail:  "Give the Linux server 1.5 to 2 GB of RAM or more."}}
}

func (SystemCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "System"
	if !p.Local || p.Flavor.Managed {
		kind := "a remote host"
		if p.Flavor.Managed {
			kind = "a cloud instance (" + p.Flavor.Name + ")"
		}
		ram := "unknown (pass -forcemem)"
		if p.MemoryKnown {
			ram = hrBytes(p.PhysicalMemory)
		}
		out := []mytuner.Advice{{ID: "system.remote", Level: mytuner.Info, Section: section,
			Title:   "Local system checks skipped",
			Message: fmt.Sprintf("The server runs on %s, so mytuner skips the host checks. Run mytuner with -os-inspect on the database host to include them.", kind),
			Detail: fmt.Sprintf("Host name: %s\nOperating system: %s\nCPU architecture: %s\nPhysical memory: %s\nDatabase uptime: %s",
				dash(p.V("hostname")), dash(p.V("version_compile_os")), dash(p.V("version_compile_machine")), ram, prettyUptime(p.SN("Uptime")))}}
		// The remote branch of the Perl also rates the RAM when --forcemem gives it.
		return append(out, sysRAM(p, section)...)
	}
	if runtime.GOOS != "linux" {
		return []mytuner.Advice{{ID: "system.not-linux", Level: mytuner.Info, Section: section,
			Title: "Local system checks skipped", Message: "The host is not a Linux server, so mytuner skips the system checks."}}
	}
	var out []mytuner.Advice
	container := sysIsContainer()
	cpus := sysCPUCores()

	// Inventory (get_system_info).
	info := []string{sysOSRelease()}
	switch {
	case container:
		info = append(info, "Machine type: container")
	case sysIsVM():
		info = append(info, "Machine type: virtual machine")
	default:
		info = append(info, "Machine type: physical machine")
	}
	info = append(info, fmt.Sprintf("CPU cores: %d", cpus))
	if container {
		info = append(info, "Host name: "+dash(p.V("hostname")), "CPU architecture: "+dash(p.V("version_compile_machine")))
	} else {
		info = append(info,
			"Operating system type: "+dash(sysRead("/proc/sys/kernel/ostype")),
			"Kernel release: "+dash(sysRead("/proc/sys/kernel/osrelease")),
			"Host name: "+dash(sysRead("/proc/sys/kernel/hostname")),
			"Network: "+dash(sysInterfaces()),
			"Name servers: "+dash(sysNameServers()))
		if f := strings.Fields(sysRead("/proc/loadavg")); len(f) >= 3 {
			info = append(info, "Load average: "+strings.Join(f[:3], " "))
		}
		if f := strings.Fields(sysRead("/proc/uptime")); len(f) > 0 {
			info = append(info, "System uptime: "+prettyUptime(num(f[0])))
		}
	}
	if p.MemoryKnown {
		if h := p.Host; h != nil && h.MemTotal > 0 {
			info = append(info, "Host RAM: "+hrBytes(float64(h.MemTotal)), "Memory budget of the server: "+hrBytes(p.PhysicalMemory))
		} else {
			info = append(info, "Physical memory: "+hrBytes(p.PhysicalMemory))
		}
	}
	if p.SN("Uptime") > 0 {
		info = append(info, "Database uptime: "+prettyUptime(p.SN("Uptime")))
	}
	msg := "The server runs on this Linux host."
	if container {
		msg = "The server runs in a container. mytuner skips the host network, process, filesystem and kernel checks."
	}
	out = append(out, mytuner.Advice{ID: "system.info", Level: mytuner.Info, Section: section,
		Title: "System", Message: msg, Detail: strings.Join(info, "\n")})

	if cpus > 1 {
		out = append(out, mytuner.Advice{ID: "system.cpu-ok", Level: mytuner.OK, Section: section,
			Title: "CPU", Message: fmt.Sprintf("The host has %d CPU cores, so at least one can serve the database.", cpus)})
	} else {
		out = append(out, mytuner.Advice{ID: "system.single-cpu", Level: mytuner.Warn, Section: section,
			Title:   "Only one CPU",
			Message: "The host has only one CPU core, shared by the database and everything else.",
			Detail:  "Add CPUs to the database server."})
	}
	out = append(out, sysRAM(p, section)...)
	if container {
		return out
	}

	// Memory of the other processes.
	if h := p.Host; h != nil && h.MemTotal > 0 {
		out = append(out, sysHostMemory(h, section)...)
	} else if p.MemoryKnown {
		omem := sysOtherProcessMemory()
		share := fmt.Sprintf("%s%% (%s of %s)", pctS(omem, p.PhysicalMemory), hrBytesRnd(omem), hrBytesRnd(p.PhysicalMemory))
		if 0.15*p.PhysicalMemory < omem {
			out = append(out, mytuner.Advice{ID: "system.other-processes-memory", Level: mytuner.Warn, Section: section,
				Title:   "Other processes use much RAM",
				Message: "Processes other than mysqld use more than 15% of the physical memory: " + share + ".",
				Detail:  "Stop the other processes or give the database a dedicated server. Do not apply memory settings before then. The OOM killer can stop mysqld."})
		} else {
			out = append(out, mytuner.Advice{ID: "system.other-processes-memory-ok", Level: mytuner.Info, Section: section,
				Title:   "Other processes",
				Message: "Processes other than mysqld use less than 15% of the physical memory: " + share + "."})
		}
	}

	out = append(out, sysFilesystems(section)...)
	out = append(out, sysKernel(p, section)...)
	return out
}

// sysRead returns a trimmed file, or "" on error.
func sysRead(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

var sysReCgroupContainer = regexp.MustCompile(`docker|kubepods|containerd|podman`)

// sysIsContainer is is_docker.
func sysIsContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if sysReCgroupContainer.MatchString(sysRead("/proc/self/cgroup")) {
		return true
	}
	switch os.Getenv("container") {
	case "docker", "podman", "lxc":
		return true
	}
	return false
}

// sysIsVM is is_virtual_machine: the hypervisor CPU flag.
func sysIsVM() bool {
	for _, l := range strings.Split(sysRead("/proc/cpuinfo"), "\n") {
		if strings.HasPrefix(l, "flags") && strings.Contains(l+" ", " hypervisor ") {
			return true
		}
	}
	return false
}

// sysCPUCores is cpu_cores: distinct physical ids times distinct core ids, else the logical CPUs.
func sysCPUCores() int {
	phys, cores := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(sysRead("/proc/cpuinfo"), "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "physical id":
			phys[strings.TrimSpace(v)] = true
		case "core id":
			cores[strings.TrimSpace(v)] = true
		}
	}
	if n := len(phys) * len(cores); n > 0 {
		return n
	}
	return runtime.NumCPU()
}

// sysOSRelease is get_os_release.
func sysOSRelease() string {
	pick := func(path, key string) string {
		for _, l := range strings.Split(sysRead(path), "\n") {
			if v, ok := strings.CutPrefix(l, key+"="); ok {
				return strings.Trim(v, `"`)
			}
		}
		return ""
	}
	if s := pick("/etc/lsb-release", "DISTRIB_DESCRIPTION"); s != "" {
		return s
	}
	if s := sysRead("/etc/system-release"); s != "" {
		return strings.SplitN(s, "\n", 2)[0]
	}
	// perl: the Perl took the first line of /etc/os-release, which is usually NAME, not the full name.
	if s := pick("/etc/os-release", "PRETTY_NAME"); s != "" {
		return s
	}
	if s := sysRead("/etc/issue"); s != "" {
		l := strings.SplitN(s, "\n", 2)[0]
		if i := strings.Index(l, `\n`); i >= 0 {
			l = strings.TrimSpace(l[:i])
		}
		return l
	}
	return "Unknown OS release"
}

// sysNameServers reads the name servers of /etc/resolv.conf.
func sysNameServers() string {
	var ns []string
	for _, l := range strings.Split(sysRead("/etc/resolv.conf"), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == "nameserver" {
			ns = append(ns, f[1])
		}
	}
	return strings.Join(ns, ", ")
}

// sysInterfaces lists the network cards that are up with their addresses (ip addr in the Perl).
func sysInterfaces() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var l []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		if len(addrs) == 0 {
			continue
		}
		var a []string
		for _, ad := range addrs {
			a = append(a, ad.String())
		}
		l = append(l, fmt.Sprintf("%s mtu %d %s", i.Name, i.MTU, strings.Join(a, " ")))
	}
	return strings.Join(l, ", ")
}

var (
	sysReDBProc   = regexp.MustCompile(`(?i)mysqld|mariadbd|garbd`)
	sysReSystemd  = regexp.MustCompile(`(?i)systemd`)
	sysPageSize   = float64(os.Getpagesize())
	sysReMountSkp = regexp.MustCompile(`^/(?:run|dev|sys|proc|snap|init)(?:/|$)`)
)

// sysOtherProcessMemory is get_other_process_memory: the resident memory of every process
// except mysqld, mariadbd, garbd, systemd and kernel threads.
func sysOtherProcessMemory() float64 {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	total := 0.0
	for _, d := range dirs {
		cmd, err := os.ReadFile(d + "/cmdline")
		if err != nil || len(cmd) == 0 { // kernel threads have no command line ([name] in ps)
			continue
		}
		c := strings.ReplaceAll(string(cmd), "\x00", " ")
		if sysReDBProc.MatchString(c) || sysReSystemd.MatchString(c) {
			continue
		}
		f := strings.Fields(sysRead(d + "/statm"))
		if len(f) < 2 {
			continue
		}
		total += num(f[1]) * sysPageSize
	}
	return total
}

// sysHumanSize is human_size: "12.34 GB".
func sysHumanSize(n float64) string {
	units := []string{"bytes", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	return fmt.Sprintf("%.2f %s", n, units[i])
}

// sysFilesystems is get_fs_info, with statfs on each mount in place of df -P and df -Pi.
func sysFilesystems(section string) []mytuner.Advice {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	var inv, full, inodes []string
	seenDev := map[uint64]bool{}
	seenMnt := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 3 {
			continue
		}
		mnt := strings.ReplaceAll(fl[1], `\040`, " ")
		if seenMnt[mnt] || sysReMountSkp.MatchString(mnt) {
			continue
		}
		// perl: df also lists read-only mounts, which are full by design (squashfs, header
		// images); they never need space, so they are left out.
		if len(fl) >= 4 && strings.HasPrefix(fl[3]+",", "ro,") {
			continue
		}
		st, ok := statFS(mnt)
		if !ok {
			continue // df leaves out pseudo filesystems with no blocks
		}
		if st.Dev != 0 {
			if seenDev[st.Dev] {
				continue // df shows a device once
			}
			seenDev[st.Dev] = true
		}
		seenMnt[mnt] = true
		used, avail, total := st.Used, st.Avail, st.Total
		pctUsed := 0
		if used+avail > 0 {
			pctUsed = int(math.Ceil(used * 100 / (used + avail)))
		}
		line := fmt.Sprintf("%s (%s): %d%% used (%s of %s)", mnt, fl[2], pctUsed, sysHumanSize(used), sysHumanSize(total))
		if pctUsed > 85 {
			full = append(full, line)
		}
		if st.Files > 0 && st.FilesFree <= st.Files { // 9p and some FUSE mounts report no real inode counts
			ip := int(math.Ceil(float64(st.Files-st.FilesFree) * 100 / float64(st.Files)))
			line += fmt.Sprintf(", %d%% of inodes", ip)
			if ip > 85 {
				inodes = append(inodes, fmt.Sprintf("%s: %d%% of the inodes used", mnt, ip))
			}
		}
		inv = append(inv, line)
	}
	sort.Strings(inv)
	var out []mytuner.Advice
	if len(inv) > 0 {
		out = append(out, mytuner.Advice{ID: "system.filesystems", Level: mytuner.Info, Section: section,
			Title: "Filesystems", Message: fmt.Sprintf("%d mounted filesystems.", len(inv)), Detail: schemaList(inv)})
	}
	if len(full) > 0 {
		out = append(out, mytuner.Advice{ID: "system.disk-space-high", Level: mytuner.Warn, Section: section,
			Title:   "Filesystems almost full",
			Message: fmt.Sprintf("%d filesystems use more than 85%% of their space.", len(full)),
			Detail:  schemaDetail("Add space to these mount points.", full)})
	}
	if len(inodes) > 0 {
		out = append(out, mytuner.Advice{ID: "system.inodes-high", Level: mytuner.Warn, Section: section,
			Title:   "Filesystems almost out of inodes",
			Message: fmt.Sprintf("%d filesystems use more than 85%% of their inodes.", len(inodes)),
			Detail:  schemaDetail("Remove files from these mount points or rebuild the filesystem with more inodes.", inodes)})
	}
	return out
}

// sysKernel is get_kernel_info.
func sysKernel(p *Probe, section string) []mytuner.Advice {
	var out []mytuner.Advice
	_, sunErr := os.Stat("/proc/sys/sunrpc")
	sunrpc := sunErr == nil
	var inv []string
	for _, k := range []string{"fs.aio-max-nr", "fs.aio-nr", "fs.nr_open", "fs.file-max",
		"sunrpc.tcp_fin_timeout", "sunrpc.tcp_max_slot_table_entries", "sunrpc.tcp_slot_table_entries", "vm.swappiness"} {
		if strings.HasPrefix(k, "sunrpc") && !sunrpc {
			continue
		}
		if v, err := p.OS.Sysctl(k); err == nil {
			inv = append(inv, k+" = "+v)
		}
	}
	if len(inv) > 0 {
		out = append(out, mytuner.Advice{ID: "system.kernel-settings", Level: mytuner.Info, Section: section,
			Title: "Kernel settings", Message: "Kernel settings that matter to the database.", Detail: strings.Join(inv, "\n")})
	}
	if v, err := p.OS.Sysctl("vm.swappiness"); err == nil && sysIsUint(v) {
		if num(v) > 10 {
			out = append(out, mytuner.Advice{ID: "system.swappiness-high", Level: mytuner.Warn, Section: section,
				Title:   "Swappiness above 10",
				Message: fmt.Sprintf("vm.swappiness is %s. Above 10, the kernel moves database memory to swap early.", v),
				Detail:  "Set vm.swappiness to 10 or lower: echo 10 > /proc/sys/vm/swappiness, and vm.swappiness=10 in /etc/sysctl.conf.",
				DocRef:  sysDocVM + "#swappiness"})
		} else {
			out = append(out, mytuner.Advice{ID: "system.swappiness-ok", Level: mytuner.Info, Section: section,
				Title: "Swappiness", Message: fmt.Sprintf("vm.swappiness is %s, 10 or lower.", v), DocRef: sysDocVM + "#swappiness"})
		}
	}
	if sunrpc {
		v, _ := p.OS.Sysctl("sunrpc.tcp_slot_table_entries")
		if v == "" || num(v) < 100 {
			out = append(out, mytuner.Advice{ID: "system.sunrpc-slots-low", Level: mytuner.Warn, Section: section,
				Title:   "Few NFS TCP slot entries",
				Message: fmt.Sprintf("sunrpc.tcp_slot_table_entries is %s, below 100.", dash(v)),
				Detail:  "Set sunrpc.tcp_slot_table_entries to 128: echo 128 > /proc/sys/sunrpc/tcp_slot_table_entries, and sunrpc.tcp_slot_table_entries=128 in /etc/sysctl.conf."})
		} else {
			out = append(out, mytuner.Advice{ID: "system.sunrpc-slots-ok", Level: mytuner.Info, Section: section,
				Title: "NFS TCP slot entries", Message: fmt.Sprintf("sunrpc.tcp_slot_table_entries is %s, 100 or more.", v)})
		}
	}
	if v, err := p.OS.Sysctl("fs.aio-max-nr"); err == nil && sysIsUint(v) {
		if num(v) < 1000000 {
			out = append(out, mytuner.Advice{ID: "system.aio-max-nr-low", Level: mytuner.Warn, Section: section,
				Title:   "Low AIO event limit",
				Message: fmt.Sprintf("fs.aio-max-nr is %s, below 1M.", v),
				Detail:  "Set fs.aio-max-nr to 1048576: echo 1048576 > /proc/sys/fs/aio-max-nr, and fs.aio-max-nr=1048576 in /etc/sysctl.conf.",
				DocRef:  sysDocFS})
		} else {
			out = append(out, mytuner.Advice{ID: "system.aio-max-nr-ok", Level: mytuner.Info, Section: section,
				Title: "AIO event limit", Message: fmt.Sprintf("fs.aio-max-nr is %s, 1M or more.", v), DocRef: sysDocFS})
		}
	}
	if v, err := p.OS.Sysctl("fs.nr_open"); err == nil && sysIsUint(v) {
		if num(v) < 1000000 {
			out = append(out, mytuner.Advice{ID: "system.nr-open-low", Level: mytuner.Warn, Section: section,
				Title:   "Low open file limit",
				Message: fmt.Sprintf("fs.nr_open is %s, below 1M.", v),
				Detail:  "Set fs.nr_open to 1048576: echo 1048576 > /proc/sys/fs/nr_open, and fs.nr_open=1048576 in /etc/sysctl.conf.",
				DocRef:  sysDocFS})
		} else {
			out = append(out, mytuner.Advice{ID: "system.nr-open-ok", Level: mytuner.Info, Section: section,
				Title: "Open file limit", Message: fmt.Sprintf("fs.nr_open is %s, 1M or more.", v), DocRef: sysDocFS})
		}
	}
	return out
}

// sysIsUint matches the Perl test /^\d+$/.
func sysIsUint(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil && s != ""
}

// sysHostMemory rates the memory of the other processes when mytuner knows the server process.
// It compares them with the RAM of the host and gives the budget that the memory advice uses.
func sysHostMemory(h *mytuner.Host, section string) []mytuner.Advice {
	total := float64(h.MemTotal)
	share := fmt.Sprintf("%s%% (%s of %s)", pctS(float64(h.OtherRSS), total), hrBytesRnd(float64(h.OtherRSS)), hrBytesRnd(total))
	detail := []string{"Host RAM: " + hrBytes(total)}
	if h.MemLimit > 0 {
		detail = append(detail, "Memory limit of the server cgroup: "+hrBytes(float64(h.MemLimit)))
	}
	if h.CPULimit > 0 {
		detail = append(detail, fmt.Sprintf("CPU limit of the server cgroup: %.2f CPUs", h.CPULimit))
	}
	detail = append(detail, "Other processes: "+hrBytes(float64(h.OtherRSS)), "Memory budget of the server: "+hrBytes(float64(h.Budget)))
	for _, o := range h.Others {
		detail = append(detail, fmt.Sprintf("  %s: %s", o.Name, hrBytesRnd(float64(o.RSS))))
	}
	if h.Dedicated {
		return []mytuner.Advice{{ID: "system.other-processes-memory-ok", Level: mytuner.Info, Section: section,
			Title:   "Dedicated host",
			Message: fmt.Sprintf("Processes outside the server use less than 15%% of the RAM: %s. The memory advice uses %s.", share, hrBytesRnd(float64(h.Budget))),
			Detail:  strings.Join(detail, "\n")}}
	}
	return []mytuner.Advice{{ID: "system.other-processes-memory", Level: mytuner.Warn, Section: section,
		Title:   "Shared host",
		Message: fmt.Sprintf("Processes outside the server use more than 15%% of the RAM: %s. The memory advice uses the rest, %s.", share, hrBytesRnd(float64(h.Budget))),
		Detail:  strings.Join(append(detail, "Give the database a dedicated host, or keep the memory settings inside the budget. The OOM killer can stop mysqld."), "\n")}}
}

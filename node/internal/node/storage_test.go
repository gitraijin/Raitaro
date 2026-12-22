package node

import (
	"testing"

	"raitaro/internal/api"
)

const lsblkText = `{"blockdevices":[
 {"name":"vda","path":"/dev/vda","type":"disk","size":130000000000,"model":null,"serial":null,"tran":"virtio","fstype":null,"label":null,"partlabel":null,"rota":true,"rm":false,"mountpoints":[null],"children":[
  {"name":"vda6","path":"/dev/vda6","type":"part","size":1,"fstype":"ext4","partlabel":"raitaro-var","mountpoints":["/var"]},
  {"name":"vda7","path":"/dev/vda7","type":"part","size":1,"fstype":"ext4","partlabel":"raitaro-data","mountpoints":["/data"]}]},
 {"name":"sda","path":"/dev/sda","type":"disk","size":4000000000000,"model":"WD Red","mountpoints":[null],"children":[{"name":"sda1","path":"/dev/sda1","type":"part","size":1,"fstype":"ntfs","label":"PHOTOS","mountpoints":[null]}]},
 {"name":"sdb","path":"/dev/sdb","type":"disk","size":4000000000000,"mountpoints":[null]},
 {"name":"sdc","path":"/dev/sdc","type":"disk","size":3000000000000,"mountpoints":[null]},
 {"name":"sdd","path":"/dev/sdd","type":"disk","size":4000000000000,"mountpoints":["/mnt/usb"]},
 {"name":"sde","path":"/dev/sde","type":"disk","size":4000000000000,"mountpoints":[null],"children":[{"name":"sde1","path":"/dev/sde1","type":"part","size":1,"fstype":"linux_raid_member","partlabel":"raitaro-pool","mountpoints":[null],"children":[{"name":"md127","path":"/dev/md127","type":"raid1","size":1,"mountpoints":["/data"]}]}]},
 {"name":"sdf","path":"/dev/sdf","type":"disk","size":4000000000000,"mountpoints":[null],"children":[{"name":"vg-x","path":"/dev/mapper/vg-x","type":"lvm","size":1,"mountpoints":[null]}]},
 {"name":"loop0","path":"/dev/loop0","type":"loop","size":4000000000000,"mountpoints":[null]},
 {"name":"sr0","path":"/dev/sr0","type":"rom","size":4000000000000,"mountpoints":[null]}]}`

func TestDisks(t *testing.T) {
	list, err := parseDisks([]byte(lsblkText))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{"vda": {"system", "raitaro-var, raitaro-data"}, "sda": {"", "PHOTOS"}, "sdb": {}, "sdc": {}, "sdd": {"used", ""}, "sde": {"pool", ""}, "sdf": {"used", ""}}
	if len(list) != len(want) {
		t.Fatal(list)
	}
	for _, d := range list {
		use, old := diskUse(d)
		if use != want[d.Name][0] || use == "" && old != want[d.Name][1] {
			t.Errorf("%s: %q %q", d.Name, use, old)
		}
	}
	tb := uint64(1e12)
	pool := &api.Pool{Level: "raid1", State: "ok", Disks: 2}
	for _, c := range []struct {
		action string
		r      api.StorageRequest
		pool   *api.Pool
		used   uint64
		ok     bool
	}{
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "sdb"}}, nil, tb, true},
		{"create", api.StorageRequest{Level: "single", Disks: []string{"sdc"}}, nil, tb, true},
		{"create", api.StorageRequest{Level: "single", Disks: []string{"sdc"}}, nil, 29 * tb / 10, false}, // does not fit
		{"create", api.StorageRequest{Level: "raid5", Disks: []string{"sda", "sdb"}}, nil, tb, false},
		{"create", api.StorageRequest{Level: "raid5", Disks: []string{"sda", "sdb", "sdc"}}, nil, 5 * tb, true},
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "sda"}}, nil, tb, false},
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "vda"}}, nil, tb, false}, // the system
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "sdd"}}, nil, tb, false}, // mounted
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "sdf"}}, nil, tb, false}, // LVM
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "../sdb"}}, nil, tb, false},
		{"create", api.StorageRequest{Level: "raid0", Disks: []string{"sda", "sdb"}}, nil, tb, false},
		{"create", api.StorageRequest{Level: "raid1", Disks: []string{"sda", "sdb"}}, pool, tb, false},
		{"add", api.StorageRequest{Disks: []string{"sda"}}, pool, tb, true},
		{"add", api.StorageRequest{Disks: []string{"sda"}}, nil, tb, false},
		{"add", api.StorageRequest{Disks: []string{"sda"}}, &api.Pool{Level: "raid5", State: "ok", Doing: "reshape"}, tb, false},
		{"replace", api.StorageRequest{Old: "sde", Disks: []string{"sda"}}, pool, tb, true},
		{"replace", api.StorageRequest{Old: "vda", Disks: []string{"sda"}}, pool, tb, false},
		{"replace", api.StorageRequest{Old: "sde", Disks: []string{"sde"}}, pool, tb, false},
		{"wipe", api.StorageRequest{}, pool, tb, false},
	} {
		if err := checkStorage(list, c.pool, c.action, c.r, c.used); (err == nil) != c.ok {
			t.Errorf("%s %+v: %v", c.action, c.r, err)
		}
	}
}

func TestUsable(t *testing.T) {
	for _, c := range []struct {
		level string
		sizes []uint64
		want  uint64
	}{{"single", []uint64{4}, 4}, {"raid1", []uint64{4, 3}, 3}, {"raid5", []uint64{4, 4, 3}, 6}, {"raid6", []uint64{4, 4, 4, 4}, 8}, {"raid10", []uint64{4, 4, 4, 4}, 8}, {"raid6", []uint64{4, 4, 4}, 0}} {
		if got := usable(c.level, c.sizes); got != c.want {
			t.Errorf("%s %v: %d", c.level, c.sizes, got)
		}
	}
}

func TestSmart(t *testing.T) {
	for text, want := range map[string]string{
		`{"smart_status":{"passed":true},"temperature":{"current":31},"power_on_time":{"hours":12}}`:                                 "ok",
		`{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"percentage_used":95}}`:                                "worn",
		`{"smart_status":{"passed":true},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":8}},{"id":9,"raw":{"value":99}}]}}`: "worn",
		`{"smart_status":{"passed":false}}`: "failing",
		`{"smartctl":{"exit_status":2}}`:    "",
	} {
		var d api.Disk
		if judge([]byte(text), &d); d.Health != want {
			t.Errorf("%s: %q", text, d.Health)
		}
	}
	md := "Personalities : [raid1]\nmd127 : active raid1 vdc1[1] vdb1[0]\n      100 blocks [2/2]\n      [=>...]  recovery = 12.6% (1/2) finish=1min\n\nunused devices: <none>\n"
	if m := recoveryRe.FindStringSubmatch(mdstatOf(md, "md127")); m == nil || m[2] != "12.6" {
		t.Error(m)
	}
}

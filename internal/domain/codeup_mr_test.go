package domain

import "testing"

func TestCodeupDeliveryMRURLs(t *testing.T) {
	for _, route := range []string{"change", "merge_request"} {
		link := "https://codeup.aliyun.com/0123456789abcdef01234567/group/repo/" + route + "/42"
		project, iid, actual, ok := ParseDeliveryMRURL(link)
		if !ok || project != "codeup:codeup.aliyun.com/0123456789abcdef01234567/group/repo" || iid != 42 || actual != link {
			t.Fatalf("parse = %q %d %q %v", project, iid, actual, ok)
		}
		host, path, ok := CodeupMRProject(project)
		if !ok || host != "codeup.aliyun.com" || path != "0123456789abcdef01234567/group/repo" {
			t.Fatal(project)
		}
		if _, _, _, ok := ExternalMRProject(project); ok {
			t.Fatal("Codeup must not be GitLab")
		}
	}
	for _, link := range []string{
		"http://codeup.aliyun.com/o/r/change/1", "https://u:p@codeup.aliyun.com/o/r/change/1",
		"https://codeup.aliyun.com/o/../r/change/1", "https://codeup.aliyun.com/o/r/change/0",
		"https://codeup.aliyun.com/o%2Fr/change/1", "https://codeup.aliyun.com/o/r/change/1?token=bad",
		"https://codeup.aliyun.com/o/r/change/1#fragment", "https://codeup.aliyun.com/o/r/change/no",
	} {
		if _, _, _, ok := ParseDeliveryMRURL(link); ok {
			t.Fatalf("accepted %s", link)
		}
	}
	if !SameGongfengMR("https://codeup.aliyun.com/o/r/change/1", "https://codeup.aliyun.com/o/r/merge_request/1") {
		t.Fatal("route variants should deduplicate")
	}
	if got := GongfengMRURL("codeup:region.example.com/o/r", 1); got != "https://region.example.com/o/r/change/1" {
		t.Fatal(got)
	}
}

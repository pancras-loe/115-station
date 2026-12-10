package api

import (
	"strings"
	"testing"
)

// NFO 必须带 <lockdata>true</lockdata>（Emby 读取后置 IsLocked，演职员顺序不被重导）
func TestNFOHasLockData(t *testing.T) {
	nfo := nfoMovie{LockData: true, Title: "坚如磐石"}
	b, err := marshalNFO(nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "<lockdata>true</lockdata>") {
		t.Errorf("NFO 缺 lockdata:/n%.200s", b)
	}
	nfo2 := nfoMovie{} // 默认 false 也输出 <lockdata>false</lockdata>（Emby 语义：显式解锁）
	b2, _ := marshalNFO(nfo2)
	if !strings.Contains(string(b2), "<lockdata>false</lockdata>") {
		t.Errorf("lockdata=false 应显式输出")
	}
}

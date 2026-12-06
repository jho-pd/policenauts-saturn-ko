# Policenauts_KO_Patch (패치 프로그램 소스)

여러 형식의 일본판 이미지(트랙별 bin+cue, 한 파일 bin+cue, CloneCD, iso+wav)를 읽고, 디스크 1·2·3을 데이터 트랙 길이로 구분한 뒤 릴리스의 xdelta 패치를 데이터 트랙(Track 1)에 적용합니다. 게임 데이터는 들어 있지 않습니다.

- `disc.go`: cue/ccd 읽기, 프리갭 처리, 데이터 트랙 읽기
- `ecc.go`, `norm.go`: 섹터를 2048바이트 데이터에서 MODE1/2352(EDC/ECC 포함)로 다시 만들어 기준 원본 모양으로 맞추기
- `vcdiff.go`: VCDIFF(xdelta3) 디코더 (LZMA 보조 압축 포함)
- `main.go`: 화면 안내, 해시 확인, 결과 파일(cue 3개 + m3u) 쓰기. 음악 트랙(Track 2)은 사용자 파일을 그대로 복사

빌드: 릴리스 zip의 `disc1.xdelta`~`disc3.xdelta` 를 이 폴더에 `d1.xdelta`~`d3.xdelta` 라는 이름으로 넣고

```
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o Policenauts_KO_Patch.exe .
```

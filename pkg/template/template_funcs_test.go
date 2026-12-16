/*
 * This file is part of remco.
 * © 2016 The Remco Authors
 *
 * For the full copyright and license information, please view the LICENSE
 * file that was distributed with this source code.
 */

package template

import (
	"net"
	"os"

	. "gopkg.in/check.v1"
)

type FunctionTestSuite struct{}

var _ = Suite(&FunctionTestSuite{})

func (s *FunctionTestSuite) TestAddFuncs(t *C) {
	in := map[string]interface{}{
		"a": "hallo",
		"b": "hello",
	}
	out := make(map[string]interface{})

	addFuncs(out, in)

	t.Check(len(out), Equals, len(in))
}

func (s *FunctionTestSuite) TestLookupIP(t *C) {
	ips, err := lookupIP("localhost")
	if err != nil {
		t.Error(err)
	}
	if len(ips) > 0 {
		t.Check(ips[0], Equals, "127.0.0.1")
	} else {
		t.Error("lookupIP failed")
	}
}

func (s *FunctionTestSuite) TestLookupSRV(t *C) {
	a := &net.SRV{Target: "a.example.test.", Port: 5269, Priority: 20}
	b := &net.SRV{Target: "b.example.test.", Port: 5269, Priority: 5}
	lookup := func(service, proto, name string) (string, []*net.SRV, error) {
		t.Check(service, Equals, "xmpp-server")
		t.Check(proto, Equals, "tcp")
		t.Check(name, Equals, "example.test")
		return "", []*net.SRV{b, a}, nil
	}

	srv, err := lookupSRVWith(lookup, "xmpp-server", "tcp", "example.test")
	t.Assert(err, IsNil)
	t.Check(srv, DeepEquals, []*net.SRV{a, b})
}

func (s *FunctionTestSuite) TestLookupSRVError(t *C) {
	want := &net.DNSError{Err: "no such host", Name: "example.test", IsNotFound: true}
	lookup := func(string, string, string) (string, []*net.SRV, error) {
		return "", nil, want
	}

	srv, err := lookupSRVWith(lookup, "xmpp-server", "tcp", "example.test")
	t.Check(err, Equals, want)
	t.Check(srv, IsNil)
}

func (s *FunctionTestSuite) TestGetEnv(t *C) {
	key := "coolEnvVar"
	expected := "mmmh lecker saure Gurken!"
	err := os.Setenv(key, expected)
	if err != nil {
		t.Error(err)
	}

	t.Check(getenv(key), Equals, expected)
}

func (s *FunctionTestSuite) TestGetEnvDefault(t *C) {
	key := "ihopethisenvvardontexists"
	expected := "default"

	t.Check(getenv(key, "default"), Equals, expected)
}

func (s *FunctionTestSuite) TestInterfaceSet(t *C) {
	set := createSet()
	set.Append("Hallo")
	set.Append("Hallo")
	set.Append(1)
	set.Append(true)
	set.Append(false)

	t.Check(len(set), Equals, 4)
	t.Check(set.Contains("Hallo"), Equals, true)
	set.Remove("Hallo")
	t.Check(len(set), Equals, 3)
	t.Check(set.Contains("Hallo"), Equals, false)
	t.Check(set.Contains(false), Equals, true)

	t.Check(len(set.SortedSet()), Equals, 3)
	t.Check(set.SortedSet()[0], Equals, "1")
	t.Check(set.SortedSet()[1], Equals, "false")
	t.Check(set.SortedSet()[2], Equals, "true")
}

func (s *FunctionTestSuite) TestTemplateMap(t *C) {
	m := createMap()
	m.Set("Hallo", "OneOneOne")
	m.Set("Test", "Snickers")
	m.Set("One", 1)

	t.Check(m.Get("Hallo"), DeepEquals, "OneOneOne")
	t.Check(m.Get("One"), DeepEquals, 1)

	m.Remove("One")
	t.Check(m.Get("One"), DeepEquals, nil)
}

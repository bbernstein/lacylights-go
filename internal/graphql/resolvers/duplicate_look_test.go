package resolvers

import (
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDuplicateLook_NumbersCopies(t *testing.T) {
	c, _, cleanup := testSetup(t)
	defer cleanup()

	createProject := func(name string) string {
		var resp struct{ CreateProject struct{ ID string } }
		require.NoError(t, c.Post(`mutation($n: String!) { createProject(input: { name: $n }) { id } }`,
			&resp, client.Var("n", name)))
		return resp.CreateProject.ID
	}
	createLook := func(projectID, name string) string {
		var resp struct{ CreateLook struct{ ID string } }
		require.NoError(t, c.Post(`mutation($p: ID!, $n: String!) {
			createLook(input: { projectId: $p, name: $n, fixtureValues: [] }) { id }
		}`, &resp, client.Var("p", projectID), client.Var("n", name)))
		return resp.CreateLook.ID
	}
	duplicate := func(id string) (string, string) {
		var resp struct{ DuplicateLook struct{ ID, Name string } }
		require.NoError(t, c.Post(`mutation($id: ID!) { duplicateLook(id: $id) { id name } }`,
			&resp, client.Var("id", id)))
		return resp.DuplicateLook.ID, resp.DuplicateLook.Name
	}

	projectID := createProject("Show")
	original := createLook(projectID, "Evening")
	createLook(createProject("Other Show"), "Evening (7)")

	copyID, name := duplicate(original)
	assert.Equal(t, "Evening (2)", name)

	_, name = duplicate(copyID)
	assert.Equal(t, "Evening (3)", name)
}

func TestDuplicateLook_NotFound(t *testing.T) {
	c, _, cleanup := testSetup(t)
	defer cleanup()

	var resp struct{ DuplicateLook struct{ ID string } }
	err := c.Post(`mutation { duplicateLook(id: "missing") { id } }`, &resp)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "look not found: missing")
}

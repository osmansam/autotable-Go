package websitestarter

import (
	"github.com/osmansam/autotableGo/models"
	"reflect"
)

// AdministratorRoutes retains the route activation/method/access settings while
// requiring a project administrator for every raw data endpoint. Account writes
// additionally retain the backend's existing management authorization boundary.
func AdministratorRoutes(routes models.Routes) models.Routes {
	value := reflect.ValueOf(&routes).Elem()
	for i := 0; i < value.NumField(); i++ {
		route := value.Field(i).Interface().(models.RouteSpec)
		route.IsAuthenticated = true
		route.IsAuthorized = true
		route.AuthorizeRole = []string{"admin", "superAdmin"}
		value.Field(i).Set(reflect.ValueOf(route))
	}
	return routes
}

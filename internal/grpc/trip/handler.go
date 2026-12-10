package trip

import (
	"time"

	tripv1 "github.com/Artem-229/avito-lab/internal/generated/trip/v1"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/addposition"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/contract"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/create"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/finish"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/get"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/listpositions"
	"github.com/Artem-229/avito-lab/internal/grpc/trip/watchpositions"
	"github.com/Artem-229/avito-lab/internal/usecase/trip/positionfeed"
)

//go:generate go tool mockgen -source=contract/contract.go -destination=mocks_test.go -package=trip
type Handler struct {
	defaults
	createHandler
	getHandler
	finishHandler
	addHandler
	listHandler
	watchHandler
}

type defaults struct {
	tripv1.UnimplementedTripServiceServer
}

type (
	createHandler = create.Handler
	getHandler    = get.Handler
	finishHandler = finish.Handler
	addHandler    = addposition.Handler
	listHandler   = listpositions.Handler
	watchHandler  = watchpositions.Handler
)

func New(creator contract.Creator, getter contract.Getter, finisher contract.Finisher, positions contract.Positions, feed *positionfeed.Feed, queryTimeout time.Duration) *Handler {
	return &Handler{
		createHandler: create.Handler{Usecase: creator},
		getHandler:    get.Handler{Usecase: getter},
		finishHandler: finish.Handler{Usecase: finisher},
		addHandler:    addposition.Handler{Usecase: positions},
		listHandler:   listpositions.Handler{Usecase: positions},
		watchHandler:  watchpositions.Handler{Usecase: getter, Feed: feed, QueryTimeout: queryTimeout},
	}
}

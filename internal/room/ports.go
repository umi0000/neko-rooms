package room

import (
	"context"
	"fmt"
	"sort"
)

type EprPorts struct {
	Min uint16
	Max uint16
}

func (manager *RoomManagerCtx) allocatePorts(ctx context.Context, sum uint16) (EprPorts, error) {
	if sum < 1 {
		return EprPorts{}, fmt.Errorf("unable to allocate 0 ports")
	}

	next := int(manager.config.EprMin)
	count := int(sum)
	ports, err := manager.getUsedPorts(ctx)
	if err != nil {
		return EprPorts{}, err
	}
	for _, port := range ports {
		if next+count-1 < int(port.Min) {
			break
		}
		if next <= int(port.Max) {
			next = int(port.Max) + 1
		}
	}
	end := next + count - 1
	if end > int(manager.config.EprMax) {
		return EprPorts{}, fmt.Errorf("unable to allocate ports: not enough ports")
	}
	return EprPorts{Min: uint16(next), Max: uint16(end)}, nil
}

func (manager *RoomManagerCtx) getUsedPorts(ctx context.Context) ([]EprPorts, error) {
	containers, err := manager.listContainers(ctx, nil)
	if err != nil {
		return nil, err
	}

	result := []EprPorts{}
	for _, container := range containers {
		labels, err := manager.extractLabels(container.Labels)
		if err != nil {
			return nil, err
		}

		result = append(result, labels.Epr)
	}

	sort.SliceStable(result, func(i, j int) bool {
		return result[i].Min < result[j].Min
	})

	return result, nil
}
